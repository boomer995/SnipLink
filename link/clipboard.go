package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image/png"
	"io"
	"net"
	"runtime"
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
// before allocating. Do not accept commands, HTML, files, paths or actions.
type frame struct {
	clip
	stamp uint64
}

func readClip(r io.Reader) (frame, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	kind, n := h[0], binary.BigEndian.Uint32(h[1:])
	if kind == 0 && n == 0 {
		return frame{}, nil
	}
	if n == 0 || (kind != kindText && kind != kindPNG) || (kind == kindText && n > maxText) || n > maxPNG {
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
	if !v.valid() {
		return frame{}, errFrame
	}
	return frame{v, stamp}, nil
}
func writeClip(w io.Writer, v frame) error {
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

func (c *controller) syncClipboard(a *attempt, conn net.Conn) error {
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
		s.Error = ""
		s.Address, _, _ = net.SplitHostPort(conn.RemoteAddr().String())
	}) {
		return context.Canceled
	}
	defer c.update(a, func(s *status) { c.recall = nil })
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	incoming := make(chan frame, 1)
	stopped := make(chan error, 1)
	go func() {
		for {
			conn.SetReadDeadline(time.Now().Add(40 * time.Second))
			v, e := readClip(conn)
			if e != nil {
				stopped <- e
				return
			}
			if v.Kind != 0 {
				select {
				case incoming <- v:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	poll := time.NewTicker(120 * time.Millisecond)
	ping := time.NewTicker(10 * time.Second)
	defer poll.Stop()
	defer ping.Stop()
	retries := 0
	var clock uint64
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
			if req.send {
				clock++
				conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if err := writeClip(conn, frame{req.v, clock}); err != nil {
					req.done <- errors.New("已复制到本机，发送失败。")
					return err
				}
				c.report(a, "已发送"+req.v.label())
			}
			req.done <- nil
		case v := <-incoming:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Concurrent copies can cross on the wire. Prefer the higher clock,
			// using the accepting device as a stable tie breaker. If the OS has a
			// fresh local copy we have not polled yet, send it on the next tick.
			if v.stamp < clock || (v.stamp == clock && host) {
				continue
			}
			clock = v.stamp
			if n := b.Revision(); n != 0 && n != rev {
				local, readErr := b.Read()
				if readErr != nil || n != b.Revision() || local.valid() {
					continue
				}
				rev = n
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
			if !v.valid() {
				c.report(a, "已跳过格式不支持或过大的内容")
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			clock++
			err := writeClip(conn, frame{v, clock})
			c.hist.record(v, name, true, rev)
			if err != nil {
				return err
			}
			c.report(a, "已发送"+v.label())
		}
	}
}
