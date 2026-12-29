package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func TestDarwinFilePasteboard(t *testing.T) {
	var id [16]byte
	rand.Read(id[:])
	b := testBoard(fmt.Sprintf("local.sniplink.tests.files.%x", id))
	defer b.Close()
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "设计 图 #1.png"), filepath.Join(dir, "文档%20📄.txt")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range [][]string{paths[:1], paths} {
		v, err := fileClip(want)
		if err != nil {
			t.Fatal(err)
		}
		// Copy local NSURLs onto a named board, then publish received file
		// references and read them through the same NSURL API as Finder.
		before := b.Revision()
		seq, err := b.put(v, 0)
		if err != nil || seq == before || seq != b.Revision() {
			t.Fatalf("local file copy failed: %v", err)
		}
		local, err := b.Read()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := filePaths(local); err != nil || !slices.Equal(got, want) {
			t.Fatalf("local file list %q, err %v", got, err)
		}
		after, err := b.Write(local)
		if err != nil || after == seq || after != b.Revision() {
			t.Fatalf("publishing received files failed: %v", err)
		}
		if echo, err := b.Read(); err != nil || echo.Kind != 0 {
			t.Fatal("received files eligible for retransmission")
		}
		pasted, err := b.read(1)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := filePaths(pasted); err != nil || !slices.Equal(got, want) {
			t.Fatalf("pasted file list %q, err %v", got, err)
		}
	}
	before := b.Revision()
	if _, err := b.Write(clip{kindFiles, []byte(`["relative"]`)}); err == nil || b.Revision() != before {
		t.Fatal("invalid file list replaced clipboard")
	}
}

func assertFileQuarantined(t *testing.T, path string) {
	t.Helper()
	value, err := exec.Command("/usr/bin/xattr", "-p", "com.apple.quarantine", path).Output()
	if err != nil || len(bytes.TrimSpace(value)) == 0 {
		t.Fatalf("missing quarantine: %v", err)
	}
}

func TestDarwinFileQuarantine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "接收文件.txt")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := markReceived(path); err != nil {
		t.Fatal(err)
	}
	assertFileQuarantined(t, path)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if markReceived(link) == nil || markReceived(filepath.Join(dir, "missing")) == nil {
		t.Fatal("non-file accepted")
	}
}

func TestDarwinFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "测试 #1.bin"), filepath.Join(dir, "空文件%20.txt")}
	payloads := [][]byte{bytes.Repeat([]byte{0, 23, 254}, 100000), {}}
	for i, path := range paths {
		if err := os.WriteFile(path, payloads[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	v, err := fileClip(paths)
	if err != nil {
		t.Fatal(err)
	}
	a, b := isolatedBoard(t), isolatedBoard(t)
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	for _, pair := range []struct {
		src, dst *isolated
		receiver *controller
	}{{a, b, j}, {b, a, h}} {
		src, dst := pair.src, pair.dst
		before := dst.Revision()
		if _, err := src.put(v, 0); err != nil {
			t.Fatal(err)
		}
		var pasted []string
		eventually(t, "received file URLs on the named pasteboard", func() bool {
			if dst.Revision() == before {
				return false
			}
			got, e := dst.read(1)
			if e != nil {
				return false
			}
			pasted, e = filePaths(got)
			return e == nil && len(pasted) == len(paths)
		})
		for i, path := range pasted {
			rel, err := filepath.Rel(pair.receiver.dir, path)
			if err != nil || !filepath.IsLocal(rel) || filepath.Base(path) != filepath.Base(paths[i]) {
				t.Fatalf("expected a new local copy of %q", filepath.Base(paths[i]))
			}
			assertFileQuarantined(t, path)
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, payloads[i]) {
				t.Fatalf("received file contents differ, err %v", err)
			}
		}
		if echo, err := dst.Read(); err != nil || echo.Kind != 0 {
			t.Fatal("received file URL was eligible for forwarding")
		}
	}
}
