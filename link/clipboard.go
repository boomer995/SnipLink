package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	kindText  byte = 1
	kindPNG   byte = 2
	maxText        = 1 << 20
	maxPNG         = 24 << 20
	maxPixels      = 32000000
)

type clip struct {
	Kind byte
	Data []byte
}
type clipboard interface {
	Revision() uint64
	Read() (clip, error)
	Write(clip) (uint64, error)
	Close()
}

func (v clip) valid() bool {
	switch v.Kind {
	case kindText:
		return len(v.Data) > 0 && len(v.Data) <= maxText && utf8.Valid(v.Data) && bytes.IndexByte(v.Data, 0) < 0
	case kindPNG:
		if len(v.Data) > maxPNG {
			return false
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(v.Data))
		return err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= 65535 && cfg.Height <= 65535 && cfg.Width <= maxPixels/cfg.Height
	}
	return false
}

func (v clip) label() string {
	if v.Kind == kindText {
		return "文字"
	}
	return "图片"
}

var errFrame = errors.New("invalid clipboard frame")

// Type, size and, for data frames, a session-local logical clock. A zero
// frame is a keepalive. Reject oversized lengths
// before allocating. Never accept system clipboard paths from the network.
type frame struct {
	clip
	stamp uint64
}

func readClip(r io.Reader) (frame, error) { return readFrame(r, false) }

func readFrame(r io.Reader, files bool) (frame, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	kind, n := h[0], binary.BigEndian.Uint32(h[1:])
	if kind == 0 && n == 0 {
		return frame{}, nil
	}
	normal := (kind == kindText && n <= maxText) || (kind == kindPNG && n <= maxPNG)
	extended := files && ((kind == kindOffer && n <= manifestLimit) || (kind == kindData && n <= chunkBytes) || ((kind == kindFinish || kind == kindReceipt) && n == 1))
	if n == 0 || !(normal || extended) {
		return frame{}, errFrame
	}
	var stamp uint64
	if err := binary.Read(r, binary.BigEndian, &stamp); err != nil {
		return frame{}, err
	}
	if stamp == 0 || stamp > 1<<62 {
		return frame{}, errFrame
	}
	v := clip{kind, make([]byte, n)}
	if _, err := io.ReadFull(r, v.Data); err != nil {
		return frame{}, err
	}
	if normal && !v.valid() {
		return frame{}, errFrame
	}
	return frame{v, stamp}, nil
}
func writeClip(w io.Writer, v frame) error {
	if v.Kind == kindFiles {
		return errFrame
	}
	var h [5]byte
	h[0] = v.Kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(v.Data)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	if len(v.Data) > 0 {
		if err := binary.Write(w, binary.BigEndian, v.stamp); err != nil {
			return err
		}
		_, err := w.Write(v.Data)
		return err
	}
	return nil
}

func (c *controller) syncClipboard(a *attempt, conn net.Conn, protocol string) error {
	files := protocol == protoFiles
	root := c.fileRoot
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if a.ctx.Err() != nil {
		return a.ctx.Err()
	}
	b, err := c.open()
	if err != nil {
		c.report(a, "无法访问本机剪贴板")
		return err
	}
	defer b.Close()
	// Record only the initial sequence number. Never read a preexisting value.
	rev := b.Revision()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	ready, err := exchange(conn, []byte("ready"))
	if err != nil || string(ready) != "ready" {
		return errFrame
	}
	recall := make(chan recallRequest)
	if !c.update(a, func(s *status) {
		c.recall = recall
		s.State = "connected"
		s.Last = ""
		switch protocol {
		case protoFiles:
			s.FileMode = "ready"
		case protoNoFiles:
			s.FileMode = "off"
		default:
			s.FileMode = "legacy"
		}
		s.Error = ""
		s.Address, _, _ = net.SplitHostPort(conn.RemoteAddr().String())
	}) {
		return context.Canceled
	}
	defer c.update(a, func(s *status) { c.recall = nil })
	ctx, cancel := context.WithCancel(a.ctx)
	var offered atomic.Uint64
	progress := func(msg string) { c.report(a, msg) }
	incoming := make(chan delivery, 2)
	stopped := make(chan error, 1)
	go func() { stopped <- readDeliveries(ctx, conn, files, root, incoming, &offered, progress) }()
	defer func() {
		cancel()
		conn.Close()
		for d := range incoming {
			d.batch.discard()
		}
	}()
	poll := time.NewTicker(120 * time.Millisecond)
	ping := time.NewTicker(10 * time.Second)
	defer poll.Stop()
	defer ping.Stop()
	retries := 0
	var clock, awaiting uint64
	send := func(v frame) error {
		conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return writeClip(conn, v)
	}
	reply := func(stamp uint64, result byte) error { return send(frame{clip{kindReceipt, []byte{result}}, stamp}) }
	c.mu.Lock()
	host := c.st.Role == "host"
	name, peer := c.st.Name, c.st.Peer
	c.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-stopped:
			return e
		case req := <-recall:
			if ctx.Err() != nil || req.ctx.Err() != nil {
				req.done <- errRecallSession
				continue
			}
			next, e := b.Write(req.v)
			if next != 0 {
				rev = next
				c.hist.skip(next)
			}
			if e != nil {
				req.done <- errRecallClipboard
				continue
			}
			awaiting = 0
			if req.send {
				clock = max(clock, offered.Load()) + 1
				conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if err := writeClip(conn, frame{req.v, clock}); err != nil {
					req.done <- errors.New("已复制到本机，发送失败。")
					return err
				}
				c.report(a, "已发送"+req.v.label())
			}
			req.done <- nil
		case d, ok := <-incoming:
			if !ok {
				return <-stopped
			}
			v := d.frame
			if ctx.Err() != nil {
				d.batch.discard()
				return ctx.Err()
			}
			if v.Kind == kindReceipt {
				if awaiting != 0 && v.stamp == awaiting {
					awaiting = 0
					switch v.Data[0] {
					case fileOK:
						c.report(a, "文件已送达，可在对方电脑粘贴")
					case fileStale:
						c.report(a, "对方已有新复制内容，请重新复制文件")
					default:
						c.report(a, "对方未能接收文件，请检查可用空间与权限")
					}
				}
				continue
			}
			// Concurrent copies can cross on the wire. Prefer the higher clock,
			// using the accepting device as a stable tie breaker. If the OS has a
			// fresh local copy we have not polled yet, send it on the next tick.
			stale := v.stamp < clock || (v.stamp == clock && host)
			if !stale {
				clock = v.stamp
				if n := b.Revision(); n != 0 && n != rev {
					local, readErr := b.Read()
					if readErr != nil || n != b.Revision() || local.valid() || local.Kind == kindFiles {
						stale = true
					} else {
						rev = n
					}
				}
			}
			if d.batch != nil {
				r := d.batch
				result := r.result
				if stale {
					result = fileStale
				}
				if result == fileOK {
					refs, e := r.publish()
					var next uint64
					if e == nil && ctx.Err() == nil {
						next, e = b.Write(refs)
					} else if e == nil {
						e = ctx.Err()
					}
					if next != 0 {
						rev = next
					}
					if e == nil {
						c.report(a, fmt.Sprintf("已接收 %d 个文件，可粘贴到文件夹", len(r.paths)))
						pruneFiles(root, r.dir, time.Now())
					} else {
						result = fileFailed
					}
				}
				if result != fileOK {
					r.discard()
					if result == fileFailed {
						c.report(a, "接收文件失败，请检查可用空间与剪贴板权限")
					}
				}
				if err := reply(v.stamp, result); err != nil {
					return err
				}
				continue
			}
			if stale {
				continue
			}
			next, e := b.Write(v.clip)
			// Suppress only this write. A subsequent user copy of identical bytes
			// has its own revision and must be delivered again.
			if next != 0 {
				rev = next
			}
			if e != nil {
				c.report(a, "写入失败，请检查剪贴板权限")
				continue
			}
			c.report(a, "已接收"+v.label())
			c.hist.record(v.clip, peer, false, rev)
		case <-ping.C:
			conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := writeClip(conn, frame{}); err != nil {
				return err
			}
		case <-poll.C:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			now := b.Revision()
			if rev == now || now == 0 {
				continue
			}
			v, e := b.Read()
			if b.Revision() != now {
				continue
			}
			if e != nil && retries < 2 {
				retries++
				continue
			}
			rev = now
			retries = 0
			if e != nil {
				c.report(a, "读取失败，请检查剪贴板权限或内容大小")
				continue
			}
			if v.Kind == 0 {
				continue
			}
			awaiting = 0
			if v.Kind == kindFiles {
				if !files {
					msg := "文件互传已关闭，请在两台电脑的共享页开启"
					if protocol == protoLegacy {
						msg = "请将另一台电脑升级至 2.1.0 或更高版本以互传文件"
					}
					c.report(a, msg)
					continue
				}
				nextClock := max(clock, offered.Load()) + 1
				s, offer, err := offerFiles(v, nextClock)
				if err != nil {
					c.report(a, err.Error())
					continue
				}
				clock = nextClock
				awaiting = clock
				if err = sendFiles(ctx, s, offer, send, progress, func() bool { return b.Revision() == rev }); err != nil {
					return err
				}
				continue
			}
			if !v.valid() {
				c.report(a, "已跳过格式不支持或过大的内容")
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			clock = max(clock, offered.Load()) + 1
			err := writeClip(conn, frame{v, clock})
			c.hist.record(v, name, true, rev)
			if err != nil {
				return err
			}
			c.report(a, "已发送"+v.label())
		}
	}
}
