package main

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

type delivery struct {
	frame
	batch *fileReceiver
}

// Keep reading while this peer is sending a large selection. This is the only
// reader. The caller is the only writer, so file chunks cannot interleave.
func readDeliveries(ctx context.Context, conn net.Conn, files bool, root string, out chan<- delivery, offered *atomic.Uint64, progress func(string)) error {
	defer close(out)
	var r *fileReceiver
	defer func() { r.discard() }()
	var last time.Time
	for {
		conn.SetReadDeadline(time.Now().Add(40 * time.Second))
		v, err := readFrame(conn, files)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r != nil && (r.stamp != v.stamp || (v.Kind != kindData && v.Kind != kindFinish)) {
			return errFrame
		}
		switch v.Kind {
		case 0:
			continue
		case kindOffer:
			r, err = newReceiver(root, v)
			if err != nil {
				return err
			}
			// A copy made after the transfer began must take precedence even
			// when it is polled before this batch reaches the clipboard.
			if v.stamp <= offered.Load() {
				return errFrame
			}
			offered.Store(v.stamp)
			last = time.Now()
			progress(fmt.Sprintf("正在接收 %d 个文件", len(r.entries)))
			continue
		case kindData:
			if r == nil || r.consume(v.Data) != nil {
				return errFrame
			}
			if time.Since(last) > 400*time.Millisecond {
				progress(fmt.Sprintf("正在接收文件 · %d%%", r.received*100/r.total))
				last = time.Now()
			}
			continue
		case kindFinish:
			if r == nil || v.Data[0] > 1 {
				return errFrame
			}
			if v.Data[0] == 0 {
				r.discard()
				r = nil
				progress("对方已取消本次文件传输")
				continue
			}
			if r.total != r.received {
				return errFrame
			}
			v.clip, err = r.finish()
			if err != nil {
				r.fail()
			}
		case kindReceipt:
			if v.Data[0] > fileStale {
				return errFrame
			}
		}
		select {
		case out <- delivery{v, r}:
			r = nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func sendFiles(ctx context.Context, s *fileSender, offer frame, send func(frame) error, progress func(string), current func() bool) error {
	defer s.close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !current() {
		return nil
	}
	progress(fmt.Sprintf("正在发送 %d 个文件", len(s.paths)))
	if err := send(offer); err != nil {
		return err
	}
	last := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		v := s.next()
		if time.Since(last) > 200*time.Millisecond || v.Kind == kindFinish {
			if !current() {
				progress("已改为发送新复制的内容")
				return send(frame{clip{kindFinish, []byte{0}}, s.stamp})
			}
			if v.Kind == kindData {
				progress(fmt.Sprintf("正在发送文件 · %d%%", s.sent*100/s.total))
				last = time.Now()
			}
		}
		if err := send(v); err != nil {
			return err
		}
		if v.Kind == kindFinish {
			if v.Data[0] == 0 {
				progress("文件已变更或读取失败，请重新复制")
			} else {
				progress("文件已发送，等待对方接收")
			}
			return nil
		}
	}
}
