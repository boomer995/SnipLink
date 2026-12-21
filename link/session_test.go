package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryBoard struct {
	mu            sync.Mutex
	value         clip
	rev           uint64
	reads, writes int
}

func (b *memoryBoard) Revision() uint64 { b.mu.Lock(); defer b.mu.Unlock(); return b.rev }
func (b *memoryBoard) Read() (clip, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads++
	return b.value, nil
}
func (b *memoryBoard) Write(v clip) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writes++
	b.rev++
	b.value = v
	return b.rev, nil
}
func (b *memoryBoard) Close()                   {}
func (b *memoryBoard) open() (clipboard, error) { return b, nil }
func (b *memoryBoard) accesses() int            { b.mu.Lock(); defer b.mu.Unlock(); return b.writes + b.reads }
func (b *memoryBoard) has(v clip) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.value.Kind == v.Kind && bytes.Equal(b.value.Data, v.Data)
}

func eventually(t *testing.T, desc string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", desc)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func waitState(t *testing.T, c *controller, state string) {
	t.Helper()
	eventually(t, c.snapshot().Name+" -> "+state, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.State == state
	})
}
func stopController(c *controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
}
func execute(t *testing.T, c *controller, action, code string) {
	t.Helper()
	if err := c.control(command{Action: action, Code: code}); err != nil {
		t.Fatalf("%s: %s", action, err)
	}
}
func textClip(s string) clip { return clip{kindText, []byte(s)} }
func picture(t *testing.T) clip {
	m := image.NewNRGBA(image.Rect(0, 0, 360, 216))
	for y := 0; y < 216; y++ {
		for x := 0; x < 360; x++ {
			m.SetNRGBA(x, y, color.NRGBA{byte(x), byte(y), byte(x + y), 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		t.Fatal(err)
	}
	return clip{kindPNG, buf.Bytes()}
}
func startLocalPair(t *testing.T, left, right func() (clipboard, error)) (*controller, *controller) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	h := newController(t.TempDir(), "Computer A", port, left)
	j := newController(t.TempDir(), "Computer B", port, right)
	t.Cleanup(func() { stopController(h); stopController(j) })
	h.bind = net.IPv4(127, 0, 0, 1)
	h.mu.Lock()
	h.beginLocked("host", "")
	h.mu.Unlock()
	// Make a harmless connection to the isolated test listener to synchronize
	// startup. An incomplete handshake must never start a clipboard session.
	eventually(t, "listen", func() bool {
		conn, e := net.DialTimeout("tcp4", ln.Addr().String(), 100*time.Millisecond)
		if e != nil {
			return false
		}
		conn.Close()
		return true
	})
	j.mu.Lock()
	j.beginLocked("join", "127.0.0.1")
	j.mu.Unlock()
	waitState(t, h, "confirm")
	waitState(t, j, "confirm")
	if len(h.snapshot().Code) != 9 || j.snapshot().Code != "" {
		t.Fatal("invalid pairing code visibility")
	}
	return h, j
}
func finishPair(t *testing.T, h, j *controller) {
	t.Helper()
	code := h.snapshot().Code
	if h.control(command{Action: "approve", Code: code}) == nil {
		t.Fatal("host consent before code entry")
	}
	execute(t, j, "approve", strings.ReplaceAll(code, " ", ""))
	eventually(t, "code accepted", func() bool { return h.snapshot().Entered })
	if j.snapshot().Paired || h.snapshot().Paired {
		t.Fatal("paired before consent")
	}
	execute(t, h, "approve", code)
	waitState(t, h, "connected")
	waitState(t, j, "connected")
}

func TestSession(t *testing.T) {
	a := &memoryBoard{rev: 1, value: textClip("private old data")}
	b := &memoryBoard{rev: 2}
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	time.Sleep(300 * time.Millisecond)
	if a.accesses()+b.accesses() != 0 {
		t.Fatal("old clipboard accessed")
	}
	text := textClip("Mac → Windows\n中文与 emoji 🌱")
	a.Write(text)
	eventually(t, "unicode", func() bool { return b.has(text) })
	time.Sleep(320 * time.Millisecond)
	if a.Revision() != 2 || b.Revision() != 3 {
		t.Fatal("clipboard echoed")
	}
	a.Write(text)
	eventually(t, "new copy of identical text", func() bool { return b.Revision() == 4 })
	pic := picture(t)
	b.Write(pic)
	eventually(t, "reverse PNG", func() bool { return a.has(pic) })
	execute(t, j, "pause", "")
	waitState(t, h, "reconnecting")
	before := a.Revision()
	b.Write(textClip("private while paused"))
	restored := newController(j.dir, "Computer B", j.port, b.open)
	t.Cleanup(func() { stopController(restored) })
	waitState(t, restored, "paused")
	execute(t, restored, "resume", "")
	waitState(t, h, "connected")
	waitState(t, restored, "connected")
	time.Sleep(270 * time.Millisecond)
	if a.Revision() != before {
		t.Fatal("replayed a paused copy")
	}
	b.Write(text)
	eventually(t, "text after resume", func() bool { return a.has(text) })
	for _, ctrl := range []*controller{h, restored} {
		config, err := os.ReadFile(ctrl.path())
		if err != nil || bytes.Contains(config, text.Data) {
			t.Fatal("config missing or clipboard persisted")
		}
		execute(t, ctrl, "forget", "")
		if _, err := os.Stat(ctrl.path()); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("forget retained identity")
		}
	}
}
func wrongCode(code string) string {
	if code == "0000 0000" {
		return "11111111"
	}
	return "00000000"
}
func TestIncorrectCodesAndCancellation(t *testing.T) {
	a, b := &memoryBoard{}, &memoryBoard{}
	h, j := startLocalPair(t, a.open, b.open)
	for i := 0; i < 3; i++ {
		execute(t, j, "approve", wrongCode(h.snapshot().Code))
		if i != 2 {
			waitState(t, j, "confirm")
		}
	}
	waitState(t, h, "idle")
	waitState(t, j, "idle")
	if a.accesses()+b.accesses() != 0 || h.snapshot().Paired || j.snapshot().Paired {
		t.Fatal("incorrect code accepted")
	}
	h, j = startLocalPair(t, a.open, b.open)
	execute(t, j, "approve", h.snapshot().Code)
	eventually(t, "pending consent", func() bool { return h.snapshot().Entered })
	execute(t, h, "cancel", "")
	waitState(t, j, "idle")
	if j.snapshot().Paired || a.accesses()+b.accesses() != 0 {
		t.Fatal("cancellation did not block sharing")
	}
}
func TestRejectChangedIdentity(t *testing.T) {
	a, b := &memoryBoard{}, &memoryBoard{}
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	execute(t, j, "pause", "")
	waitState(t, h, "reconnecting")
	j.mu.Lock()
	j.pair.Seed = make([]byte, 32)
	j.mu.Unlock()
	execute(t, j, "resume", "")
	eventually(t, "changed client rejected", func() bool { return strings.Contains(h.snapshot().Error, "身份") })
	if h.snapshot().State == "connected" || j.snapshot().State == "connected" {
		t.Fatal("unexpected trust")
	}
}
func TestFrameAndLocalAPI(t *testing.T) {
	b := &memoryBoard{}
	c := newController(t.TempDir(), "Device", defaultPort, b.open)
	for _, s := range []string{"example.com", "8.8.8.8", "0.0.0.0", "127.0.0.1", "::1", "192.168.1.1:80"} {
		if c.control(command{Action: "join", Address: s}) == nil {
			t.Fatal("accepted non-LAN peer")
		}
	}
	for _, buf := range [][]byte{{kindPNG, 2, 0, 0, 0}, {kindText, 0, 0, 0, 1, 0}, {kindText, 0, 0, 0, 1, 255}, {77, 0, 0, 0, 0}, {kindPNG, 0, 0, 0, 1, 33}} {
		if _, e := readClip(bytes.NewReader(buf)); e == nil {
			t.Fatal("malformed frame accepted")
		}
	}
	api := handler(c, "127.0.0.1:40000", "sample")
	for _, test := range []struct {
		origin, token, host string
		want                int
	}{
		{"", "", "127.0.0.1:40000", 401},
		{"https://other.test", "sample", "127.0.0.1:40000", 403},
		{"", "sample", "other.test", 403},
		{"http://127.0.0.1:40000", "sample", "127.0.0.1:40000", 200},
	} {
		req := httptest.NewRequest("POST", "http://"+test.host+"/api/control", strings.NewReader(`{"action":"cancel"}`))
		req.Header.Set("Authorization", "Bearer "+test.token)
		req.Header.Set("Origin", test.origin)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != test.want {
			t.Fatalf("got %d want %d", w.Code, test.want)
		}
	}
}

func TestConcurrentCopiesConverge(t *testing.T) {
	a, b := &memoryBoard{}, &memoryBoard{}
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	one, two := textClip("one"), textClip("two")
	a.Write(one)
	b.Write(two)
	same := func() bool { return (a.has(one) && b.has(one)) || (a.has(two) && b.has(two)) }
	eventually(t, "simultaneous copies converge", same)
	time.Sleep(360 * time.Millisecond)
	if !same() {
		t.Fatal("concurrent copies diverged")
	}
}
