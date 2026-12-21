package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// All keys are disposable. The loader clears its input, so each request
// gets a new slice. These tests never access a real clipboard or keychain.
func fixtureHistory(root string, value byte) *historyStore {
	h := newHistory(root)
	h.key = func(string, bool) ([]byte, error) { return bytes.Repeat([]byte{value}, 32), nil }
	return h
}

func TestHistoryStorePersistence(t *testing.T) {
	root := t.TempDir()
	h := fixtureHistory(root, 17)
	h.key = func(string, bool) ([]byte, error) { t.Fatal("lookup before opt-in"); return nil, nil }
	if err := h.load(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.dir); !os.IsNotExist(err) {
		t.Fatal("created a history directory before opt-in")
	}
	h = fixtureHistory(root, 17)
	if err := h.load(true); err != nil {
		t.Fatal(err)
	}
	const marker = "synthetic-history-content-机密"
	const source = "synthetic-device-name-电脑"
	text := textClip(marker + strings.Repeat("📎", 500))
	pic := picture(t)
	if err := h.insert(text, source, true); err != nil {
		t.Fatal(err)
	}
	if err := h.insert(pic, source, false); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(h.dir)
	if err != nil || len(files) != 3 {
		t.Fatalf("unexpected store files: %v %v", len(files), err)
	}
	for _, f := range files {
		data, err := os.ReadFile(h.path(f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range [][]byte{[]byte(marker), []byte(source), pic.Data[:20]} {
			if bytes.Contains(data, secret) {
				t.Fatalf("plaintext in %s", f.Name())
			}
		}
	}
	bad := fixtureHistory(root, 18)
	if err := bad.load(true); !errors.Is(err, errHistoryRead) || bad.box != nil || len(bad.data.Items) != 0 {
		t.Fatal("wrong key did not fail closed")
	}
	good := fixtureHistory(root, 17)
	if err := good.load(false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.data.Items, good.data.Items) || len(good.data.Items) != 2 {
		t.Fatal("catalog did not survive reload")
	}
	imageEntry, textEntry := good.data.Items[0], good.data.Items[1]
	if imageEntry.Width != 360 || imageEntry.Height != 216 || imageEntry.Local || !textEntry.Local || len([]rune(textEntry.Text)) != 400 {
		t.Fatal("incorrect image metadata, source or preview")
	}
	for id, want := range map[string]clip{imageEntry.ID: pic, textEntry.ID: text} {
		got, err := good.lookup(id)
		if err != nil || got.Kind != want.Kind || !bytes.Equal(got.Data, want.Data) {
			t.Fatal("full payload failed to round trip")
		}
	}
}

func TestHistoryStoreDedupAndRepair(t *testing.T) {
	root := t.TempDir()
	h := fixtureHistory(root, 9)
	if err := h.load(true); err != nil {
		t.Fatal(err)
	}
	v := textClip("same value")
	if err := h.insert(v, "A", true); err != nil {
		t.Fatal(err)
	}
	item := &h.data.Items[0]
	id := item.ID
	item.Pinned, item.Favorite = true, true
	if err := h.insert(textClip("other text"), "A", true); err != nil {
		t.Fatal(err)
	}
	path := h.path(id + ".bin")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, err := h.lookup(id); !errors.Is(err, errHistoryRead) || got.Kind != 0 {
		t.Fatal("missing payload exposed a preview as the full clip")
	}
	if err := h.insert(v, "B", false); err != nil {
		t.Fatal(err)
	}
	h = fixtureHistory(root, 9)
	if err := h.load(false); err != nil {
		t.Fatal(err)
	}
	head := h.data.Items[0]
	if len(h.data.Items) != 2 || head.ID != id || !head.Pinned || !head.Favorite || head.Local || head.Device != "B" {
		t.Fatal("recopy lost identity, ordering, source or flags")
	}
	if got, err := h.lookup(id); err != nil || !bytes.Equal(got.Data, v.Data) {
		t.Fatal("recopy did not repair missing item")
	}
	// Equal-sized ciphertext from another item cannot be pasted under this ID.
	other, err := os.ReadFile(h.path(h.data.Items[1].ID + ".bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, other, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := h.lookup(id); !errors.Is(err, errHistoryRead) || got.Kind != 0 {
		t.Fatal("swapped payload accepted")
	}
	if err := os.Remove(h.path(indexFile)); err != nil {
		t.Fatal(err)
	}
	if err := fixtureHistory(root, 9).load(true); !errors.Is(err, errHistoryRead) {
		t.Fatal("reset a store with a missing catalog and surviving blobs")
	}
}

func TestHistoryStoreEvictionAndClear(t *testing.T) {
	root := t.TempDir()
	h := fixtureHistory(root, 8)
	h.data.Limit = 20
	if err := h.load(true); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 20)
	for i := range ids {
		if err := h.insert(textClip(fmt.Sprint(i)), "A", true); err != nil {
			t.Fatal(err)
		}
		ids[i] = h.data.Items[0].ID
	}
	h.data.Items[19].Pinned = true
	h.data.Items[18].Favorite = true
	if err := h.insert(textClip("new"), "A", true); err != nil {
		t.Fatal(err)
	}
	if len(h.data.Items) != 20 || h.data.Items[0].Text != "new" || h.data.Items[19].ID != ids[0] || h.data.Items[18].ID != ids[1] {
		t.Fatal("wrong item evicted")
	}
	if _, err := os.Stat(h.path(ids[2] + ".bin")); !os.IsNotExist(err) {
		t.Fatal("orphaned evicted payload")
	}
	if _, err := h.lookup(ids[2]); !errors.Is(err, errHistoryMissing) {
		t.Fatal("evicted clip still retrievable")
	}
	for i := range h.data.Items {
		h.data.Items[i].Pinned = true
	}
	if err := h.insert(textClip("overflow"), "A", true); err == nil || len(h.data.Items) != 20 {
		t.Fatal("overwrote a protected item")
	}
	if err := h.commit(historyIndex{Limit: 20}); err != nil {
		t.Fatal(err)
	}
	if len(h.data.Items) != 0 {
		t.Fatal("cached entries not cleared")
	}
	orphan := h.path(strings.Repeat("a", 32) + ".bin")
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	reload := fixtureHistory(root, 8)
	if err := reload.load(false); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(h.dir)
	if err != nil || len(files) != 1 || files[0].Name() != indexFile || len(reload.data.Items) != 0 || reload.data.Limit != 20 {
		t.Fatal("removed payloads or stale catalog entries survived clear")
	}
}

func TestHistoryStoreByteCapacity(t *testing.T) {
	// Use synthetic sizes to hit the exact bound without allocating 64 MiB.
	index := historyIndex{Limit: 100, Items: []historyEntry{
		{Size: 24 << 20}, {Size: 24 << 20}, {Size: 16 << 20},
	}}
	index.Items[2].Pinned = true
	trimHistory(&index)
	if len(index.Items) != 3 {
		t.Fatal("eviction below or at byte limit")
	}
	index.Items = append([]historyEntry{{Size: 1}}, index.Items...)
	trimHistory(&index)
	if len(index.Items) != 3 || index.Items[0].Size != 1 || !index.Items[2].Pinned {
		t.Fatal("did not evict oldest unprotected clip above byte limit")
	}
}
