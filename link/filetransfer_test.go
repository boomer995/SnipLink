package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeSelection(t *testing.T, files ...[]byte) clip {
	t.Helper()
	var paths []string
	for _, data := range files {
		p := filepath.Join(t.TempDir(), "样本 001 🚀.bin")
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	v, err := fileClip(paths)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFileSessionAndToggle(t *testing.T) {
	a, b := &memoryBoard{}, &memoryBoard{}
	old := makeSelection(t, []byte("old"))
	a.Write(old)
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	for _, c := range []*controller{h, j} {
		if s := c.snapshot(); !s.FilesEnabled || s.FileMode != "ready" {
			t.Fatal("default file mode")
		}
	}
	time.Sleep(255 * time.Millisecond)
	if b.Revision() != 0 {
		t.Fatal("sent pre-connection file")
	}
	large := bytes.Repeat([]byte{0, 26, 128, 255, 70}, 6<<20)
	payloads := [][]byte{nil, large, []byte("末尾"), nil}
	v := makeSelection(t, payloads...)
	if v.valid() {
		t.Fatal("local file paths eligible for history")
	}
	a.Write(v)
	eventually(t, "file delivery acknowledgement", func() bool { return strings.Contains(h.snapshot().Last, "已送达") })
	received, _ := b.Read()
	paths, err := filePaths(received)
	if err != nil || len(paths) != len(payloads) {
		t.Fatal(err)
	}
	for i, p := range paths {
		if !strings.HasPrefix(p, filepath.Join(j.dir, "ReceivedFiles")+string(os.PathSeparator)) {
			t.Fatal("path not in local cache")
		}
		d, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(d, payloads[i]) {
			t.Fatalf("payload %d changed", i)
		}
	}
	if !strings.Contains(filepath.Base(paths[1]), "(2)") {
		t.Fatal("collision overwrote first file")
	}
	time.Sleep(260 * time.Millisecond)
	if b.Revision() != 1 || a.Revision() != 2 {
		t.Fatal("received files echoed")
	}
	// Repeat the same selection, then send in the opposite direction.
	a.Write(v)
	eventually(t, "deliberate second copy", func() bool { return b.Revision() == 2 })
	b.Write(makeSelection(t, []byte("reverse")))
	eventually(t, "reverse", func() bool { return a.Revision() == 4 })
	got, _ := a.Read()
	paths, err = filePaths(got)
	if err != nil || len(paths) != 1 {
		t.Fatal("reverse paths")
	}
	if d, err := os.ReadFile(paths[0]); err != nil || string(d) != "reverse" {
		t.Fatal("reverse content")
	}

	execute(t, j, "files-off", "")
	eventually(t, "downgrade to text/images", func() bool {
		return h.snapshot().FileMode == "off" && j.snapshot().FileMode == "off" && j.snapshot().State == "connected"
	})
	if j.snapshot().FilesEnabled || !h.snapshot().FilesEnabled {
		t.Fatal("local switch not independent")
	}
	a.Write(old)
	eventually(t, "disabled report", func() bool { return strings.Contains(h.snapshot().Last, "已关闭") })
	if b.Revision() != 3 {
		t.Fatal("sent a disabled file")
	}
	text := textClip("normal text")
	a.Write(text)
	eventually(t, "text during opt out", func() bool { return b.has(text) })
	execute(t, j, "pause", "")
	restored := newController(j.dir, "Computer B", j.port, b.open)
	t.Cleanup(func() { stopController(restored) })
	if restored.snapshot().FilesEnabled || restored.snapshot().State != "paused" {
		t.Fatal("settings not persisted")
	}
	execute(t, restored, "files-on", "")
	if restored.snapshot().State != "paused" {
		t.Fatal("enabling files resumed sharing")
	}
	execute(t, restored, "resume", "")
	waitState(t, restored, "connected")
	b.Write(old)
	eventually(t, "enabled again", func() bool { return strings.Contains(restored.snapshot().Last, "已送达") })
}

func TestFileSelectionValidation(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "a/b", "a\\b", "a:b", "file. ", "CON", "PRN.log", "com1.x", "Lpt³", "A\x00b", "x\u202eexe", "C:\\test", strings.Repeat("a", 256)} {
		if portableName(name) {
			t.Errorf("unsafe name %q", name)
		}
	}
	for _, name := range []string{"a.doc", "样本 01 🌱.exe", "COM12", "file(3).txt", ".gitignore"} {
		if !portableName(name) {
			t.Errorf("unexpected refusal %q", name)
		}
	}
	v := makeSelection(t, []byte("test"))
	if writeClip(&bytes.Buffer{}, frame{v, 1}) == nil {
		t.Fatal("leaked local paths to wire")
	}
	p, _ := filePaths(v)
	if _, err := fileClip([]string{"relative"}); err == nil {
		t.Fatal("accepted relative path")
	}
	dir := t.TempDir()
	d, _ := fileClip([]string{dir})
	if _, _, err := offerFiles(d, 1); err == nil {
		t.Fatal("accepted directory")
	}
	link := filepath.Join(dir, "sym")
	if os.Symlink(p[0], link) == nil {
		symlink, _ := fileClip([]string{link})
		if _, _, err := offerFiles(symlink, 1); err == nil {
			t.Fatal("followed link")
		}
	}
	s, offer, err := offerFiles(v, 1)
	if err != nil || bytes.Contains(offer.Data, []byte(filepath.Dir(p[0]))) {
		t.Fatal("leaked sender directory")
	}
	defer s.close()
	if err := os.WriteFile(p[0], []byte("changed after copy"), 0600); err != nil {
		t.Fatal(err)
	}
	if f := s.next(); f.Kind != kindFinish || f.Data[0] != 0 {
		t.Fatal("sent changed file")
	}
	if err := os.Truncate(p[0], maxBatchBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := offerFiles(v, 2); err == nil {
		t.Fatal("accepted oversized selection")
	}
}

func TestFileWireRejectAndCleanup(t *testing.T) {
	for _, entries := range [][]fileInfo{nil, {}, {{"../x", 2}}, {{"ok", -1}}, {{"a", maxBatchBytes}, {"b", 1}}, {{"a:b", 1}}, make([]fileInfo, maxFileItems+1)} {
		data, _ := json.Marshal(entries)
		if _, err := newReceiver(t.TempDir(), frame{clip{kindOffer, data}, 1}); err == nil {
			t.Fatal("malformed manifest accepted")
		}
	}
	for _, raw := range [][]byte{{kindFiles, 0, 0, 0, 1}, {kindOffer, 0, 4, 0, 0}, {kindData, 0, 4, 0, 1}, {kindFinish, 0, 0, 0, 2}} {
		if _, err := readFrame(bytes.NewReader(raw), true); err == nil {
			t.Fatal("malformed file header accepted")
		}
	}
	v := makeSelection(t, []byte("data"))
	_, offer, err := offerFiles(v, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tail := range [][]frame{
		{{clip{kindData, []byte("da")}, 1}},
		{{clip{kindData, []byte("data!")}, 1}},
		{{clip{kindData, []byte("data")}, 2}},
		{{clip{kindData, []byte("d")}, 1}, {clip{kindFinish, []byte{1}}, 1}},
		{{clip{kindData, []byte("data")}, 1}, {clip{kindFinish, []byte{0}}, 1}},
	} {
		root := t.TempDir()
		client, server := net.Pipe()
		out := make(chan delivery, 2)
		go func() {
			defer client.Close()
			writeClip(client, offer)
			for _, v := range tail {
				writeClip(client, v)
			}
		}()
		readDeliveries(context.Background(), server, true, root, out, &atomic.Uint64{}, func(string) {})
		server.Close()
		if len(out) != 0 {
			t.Fatal("published incomplete batch")
		}
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatal("partial files remain", err)
		}
	}
}

func TestFileCachePruning(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "transfer-1003")
	user := filepath.Join(dir, "not-app-data")
	for _, path := range []string{keep, user, filepath.Join(dir, "transfer-1002")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	pruneFiles(dir, keep, time.Now().Add(25*time.Hour))
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 || files[0].Name() != filepath.Base(user) || files[1].Name() != filepath.Base(keep) {
		t.Fatal("pruned wrong directory")
	}
}

// Exercise negotiation with both roles of the original text/image-only client.
func TestFileLegacyTLS(t *testing.T) {
	for _, legacyHost := range []bool{true, false} {
		server, _ := tlsConfig(pairing{Role: "host", Seed: make([]byte, 32)})
		client, _ := tlsConfig(pairing{Role: "join", Seed: bytes.Repeat([]byte{1}, 32)})
		cfg := client
		if legacyHost {
			cfg = server
		}
		cfg.NextProtos = []string{protoLegacy}
		cl, sv := net.Pipe()
		cl.SetDeadline(time.Now().Add(3 * time.Second))
		sv.SetDeadline(time.Now().Add(3 * time.Second))
		s, c := tls.Server(sv, server), tls.Client(cl, client)
		done := make(chan error, 1)
		go func() { done <- s.Handshake() }()
		if err := c.Handshake(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for _, peer := range []*tls.Conn{c, s} {
			if peer.ConnectionState().NegotiatedProtocol != protoLegacy {
				t.Fatal("unexpected protocol")
			}
		}
		cl.Close()
		sv.Close()
	}
	var wire bytes.Buffer
	if err := writeClip(&wire, frame{clip{kindOffer, []byte("[]")}, 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := readClip(&wire); err == nil {
		t.Fatal("old protocol accepted file offer")
	}
}

func TestSimultaneousFileBatches(t *testing.T) {
	a, b := &memoryBoard{}, &memoryBoard{}
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	one, two := bytes.Repeat([]byte("X"), 5<<20), bytes.Repeat([]byte("Y"), 5<<20)
	va, vb := makeSelection(t, one), makeSelection(t, two)
	a.Write(va)
	b.Write(vb)
	eventually(t, "simultaneous file copies converge", func() bool {
		if a.Revision()+b.Revision() != 3 {
			return false
		}
		var content [][]byte
		for _, board := range []*memoryBoard{a, b} {
			v, _ := board.Read()
			p, err := filePaths(v)
			if err != nil || len(p) != 1 {
				return false
			}
			d, err := os.ReadFile(p[0])
			if err != nil {
				return false
			}
			content = append(content, d)
		}
		return slices.Equal(content[0], content[1]) && len(content[0]) == len(one)
	})
}

// Stall the data behind a real offer. The joiner must not lose a newer copy
// just because the host sent the first chunk before it.
func TestNewCopyWhileReceiving(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer.SetDeadline(time.Now().Add(5 * time.Second))
	board := &memoryBoard{rev: 1}
	c := newController(t.TempDir(), "joiner", 1, board.open)
	ctx, cancel := context.WithCancel(context.Background())
	a := &attempt{ctx: ctx, cancel: cancel}
	c.current = a
	c.st.Role = "join"
	done := make(chan error, 1)
	go func() { done <- c.syncClipboard(a, conn, protoFiles) }()
	defer func() { cancel(); <-done }()
	if _, err := exchange(peer, []byte("ready")); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, "connected")
	v := makeSelection(t, []byte("the file"))
	_, offer, err := offerFiles(v, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeClip(peer, offer); err != nil {
		t.Fatal(err)
	}
	eventually(t, "offer noticed", func() bool { return strings.Contains(c.snapshot().Last, "正在接收") })
	fresh := textClip("newer copy")
	board.Write(fresh)
	got, err := readFrame(peer, true)
	if err != nil || got.Kind != kindText || got.stamp <= offer.stamp {
		t.Fatalf("newer copy lost: %v stamp %d", err, got.stamp)
	}
	if err := writeClip(peer, frame{clip{kindData, []byte("the file")}, 1}); err != nil {
		t.Fatal(err)
	}
	if err := writeClip(peer, frame{clip{kindFinish, []byte{1}}, 1}); err != nil {
		t.Fatal(err)
	}
	receipt, err := readFrame(peer, true)
	if err != nil || receipt.Kind != kindReceipt || receipt.Data[0] != fileStale || !board.has(fresh) {
		t.Fatal("file overwrote a more recent copy")
	}
}
