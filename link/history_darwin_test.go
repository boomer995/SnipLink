package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"testing"
)

// Independent users of the same named board should close their handles,
// but only the test's owner can release the shared pasteboard itself.
type historyBoardHandle struct {
	*macBoard
	wg *sync.WaitGroup
}

func (b historyBoardHandle) Close() { b.wg.Done() }

func TestDarwinHistoryNamedBoard(t *testing.T) {
	var id [16]byte
	rand.Read(id[:])
	b := testBoard(fmt.Sprintf("local.sniplink.tests.history.%x", id))
	var wg sync.WaitGroup
	defer func() { wg.Wait(); b.Close() }()
	c := newController(t.TempDir(), "Desktop", defaultPort, func() (clipboard, error) {
		wg.Add(1)
		return historyBoardHandle{b, &wg}, nil
	})
	stubHistory(t, c)
	if err := c.enableHistory(true); err != nil {
		t.Fatal(err)
	}
	defer c.hist.disable()
	v := picture(t)
	if _, err := b.put(v, 0); err != nil {
		t.Fatal(err)
	}
	eventually(t, "capture named pasteboard image", func() bool { return len(*c.historySnapshot(0, "").Items) == 1 })
	e := (*c.historySnapshot(0, "").Items)[0]
	if _, err := b.put(textClip("测试文字"), 0); err != nil {
		t.Fatal(err)
	}
	eventually(t, "capture named pasteboard text", func() bool { return len(*c.historySnapshot(0, "").Items) == 2 })
	if err := c.historyAction(context.Background(), historyCommand{Action: "copy", ID: e.ID}); err != nil {
		t.Fatal(err)
	}
	pasted, err := b.read(1)
	if err != nil || !bytes.Equal(pasted.Data, v.Data) {
		t.Fatal("incorrect PNG")
	}
	if next, err := b.Read(); err != nil || next.Kind != 0 {
		t.Fatal("restored PNG was eligible for forwarding")
	}
}
