package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"testing"
	"time"
)

type isolated struct {
	*macBoard
	closed chan struct{}
}

func (b *isolated) Close()                   { close(b.closed) }
func (b *isolated) open() (clipboard, error) { return b, nil }
func isolatedBoard(t *testing.T) *isolated {
	var id [16]byte
	rand.Read(id[:])
	b := &isolated{testBoard(fmt.Sprintf("local.sniplink.tests.%x", id)), make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-b.closed:
			b.macBoard.Close()
		case <-time.After(2 * time.Second):
			t.Error("native pasteboard did not close")
		}
	})
	return b
}

// Two real, uniquely named NSPasteboards over loopback. Neither the general
// pasteboard nor the desktop is involved, even when the test fails.
func TestDarwinClipboardRoundTrip(t *testing.T) {
	a, b := isolatedBoard(t), isolatedBoard(t)
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	for _, v := range []clip{textClip("你好，Hello 🖼️\n第二行"), picture(t)} {
		for _, pair := range [][2]*isolated{{a, b}, {b, a}} {
			src, dst := pair[0], pair[1]
			before := dst.Revision()
			start := time.Now()
			if _, err := src.put(v, 0); err != nil {
				t.Fatal(err)
			}
			eventually(t, v.label(), func() bool {
				if before == dst.Revision() {
					return false
				}
				got, e := dst.read(1)
				return e == nil && got.Kind == v.Kind && bytes.Equal(got.Data, v.Data)
			})
			t.Logf("loopback %s (%d bytes) %s", v.label(), len(v.Data), time.Since(start).Round(time.Millisecond))
			if got, e := dst.Read(); e != nil || got.Kind != 0 {
				t.Fatal("received data was eligible to be sent back")
			}
		}
	}
	corrupt := picture(t)
	corrupt.Data = corrupt.Data[:50]
	before := a.Revision()
	if _, e := a.Write(corrupt); e == nil || before != a.Revision() {
		t.Fatal("truncated PNG replaced clipboard")
	}
}
