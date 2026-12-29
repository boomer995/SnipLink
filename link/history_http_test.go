package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func stubHistory(t *testing.T, c *controller) {
	t.Helper()
	c.hist.mu.Lock()
	c.hist.key = func(string, bool) ([]byte, error) { return bytes.Repeat([]byte{37}, 32), nil }
	c.hist.mu.Unlock()
	t.Cleanup(func() { c.hist.disable() })
}

func TestHistoryOfflineAndHTTP(t *testing.T) {
	b := &memoryBoard{rev: 1, value: textClip("private old clipboard")}
	c := newController(t.TempDir(), "Mac", defaultPort, b.open)
	stubHistory(t, c)
	const host = "127.0.0.1:55554"
	handler := handler(c, host, "session")
	call := func(url, body, token, contentType string, want int) []byte {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "http://"+host+url, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+token)
		wr := httptest.NewRecorder()
		handler.ServeHTTP(wr, req)
		if wr.Code != want || wr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected %s response %d, want %d", url, wr.Code, want)
		}
		return wr.Body.Bytes()
	}
	api := func(body string) historyState {
		t.Helper()
		var s historyState
		if err := json.Unmarshal(call("/api/history", body, "session", "application/json", 200), &s); err != nil || s.Error != "" || s.Items == nil {
			t.Fatalf("state: %v %s", err, s.Error)
		}
		return s
	}
	for _, url := range []string{"/history", "/history.css", "/history.js"} {
		if len(call(url, "", "", "", 200)) == 0 {
			t.Fatal("empty static asset")
		}
	}
	call("/api/history", "", "", "", 401)
	call("/api/history", `{"action":"enable"}`, "session", "text/plain", 400)
	call("/api/history", strings.Repeat("x", 16385), "session", "application/json", 400)
	call("/api/history", `{"action":"limit","limit":-1}`, "session", "application/json", 400)
	s := api("")
	if s.Enabled || s.Limit != 100 || s.Connected || c.current != nil || len(*s.Items) > 0 {
		t.Fatal("history page must be opt-in and independent of discovery")
	}
	if _, err := os.Stat(c.hist.dir); !os.IsNotExist(err) {
		t.Fatal("opened storage before opt-in")
	}
	api(`{"action":"limit","limit":20}`)
	if newHistory(c.dir).data.Limit != 20 {
		t.Fatal("retention was not saved")
	}
	if !api(`{"action":"enable"}`).Enabled || !c.hist.optedIn() {
		t.Fatal("enable failed")
	}
	time.Sleep(260 * time.Millisecond)
	if b.accesses() != 0 {
		t.Fatal("read old item")
	}
	v := textClip(strings.Repeat("字", 440) + "abcDE-unicode⭐")
	b.Write(v)
	eventually(t, "offline text", func() bool { return len(*api("").Items) == 1 })
	e := (*api("").Items)[0]
	if len([]rune(e.Text)) != 400 || !e.Local || e.Device != "Mac" {
		t.Fatal("preview")
	}
	if len(*api(`{"action":"search","query":"de-Unicode⭐"}`).Items) != 1 || len(*api(`{"action":"search","query":"missing"}`).Items) != 0 {
		t.Fatal("full text search")
	}
	path := "/api/history/item/" + e.ID
	call(path, "", "wrong", "", 401)
	if !bytes.Equal(call(path, "", "session", "", 200), v.Data) {
		t.Fatal("full text truncated")
	}
	call(path, "{}", "session", "application/json", 405)
	call("/api/history/item/../../pairing.dat", "", "session", "", 404)
	img := picture(t)
	b.Write(img)
	eventually(t, "offline PNG", func() bool { return len(*api("").Items) == 2 })
	s = api("")
	pic := (*s.Items)[0]
	if pic.Kind != "image" || pic.Width != 360 || pic.Height != 216 || pic.Device != "Mac" {
		t.Fatal("PNG metadata")
	}
	if got := call("/api/history?version="+strconv.FormatUint(s.Version, 10), "", "session", "", 200); bytes.Contains(got, []byte(`"items"`)) {
		t.Fatal("unchanged poll returned private data")
	}
	p := "/api/history/item/" + pic.ID
	if !bytes.Equal(call(p, "", "session", "", 200), img.Data) {
		t.Fatal("preview reencoded PNG")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(call(p+"?thumb=1", "", "session", "", 200)))
	if err != nil || cfg.Width != 144 || cfg.Height != 86 {
		t.Fatal("thumbnail")
	}
	action := func(a, id string) historyState { return api(`{"action":"` + a + `","id":"` + id + `","value":true}`) }
	action("favorite", e.ID)
	first := (*action("pin", e.ID).Items)[0]
	if first.ID != e.ID || !first.Favorite || !first.Pinned {
		t.Fatal("ordering/flags")
	}
	action("copy", e.ID)
	if !b.has(v) {
		t.Fatal("offline copy failed")
	}
	call("/api/history", `{"action":"share","id":"`+pic.ID+`"}`, "session", "application/json", 400)
	if !b.has(v) {
		t.Fatal("disconnected send changed local clipboard")
	}
	if api(`{"action":"disable"}`).Enabled || c.hist.optedIn() {
		t.Fatal("failed to stop")
	}
	b.Write(textClip("after disable"))
	time.Sleep(270 * time.Millisecond)
	if len(*api("").Items) != 2 {
		t.Fatal("history captured after stop")
	}
	if len(*action("delete", e.ID).Items) != 1 {
		t.Fatal("delete")
	}
	call(path, "", "session", "", 404)
	if len(*api(`{"action":"clear"}`).Items) != 0 || !b.has(textClip("after disable")) {
		t.Fatal("clear changed system clipboard")
	}
	call(p, "", "session", "", 404)
}

func TestHistorySharingRequiresExplicitSend(t *testing.T) {
	a, b := &memoryBoard{rev: 1}, &memoryBoard{rev: 1}
	h, j := startLocalPair(t, a.open, b.open)
	finishPair(t, h, j)
	for _, c := range []*controller{h, j} {
		stubHistory(t, c)
		if err := c.enableHistory(true); err != nil {
			t.Fatal(err)
		}
	}
	check := func(c *controller, count int) historyItem {
		t.Helper()
		eventually(t, "history count", func() bool { return len(*c.historySnapshot(0, "").Items) == count })
		return (*c.historySnapshot(0, "").Items)[0]
	}
	v := textClip("macOS → Windows")
	a.Write(v)
	local, remote := check(h, 1), check(j, 1)
	if !local.Local || remote.Local || remote.Device != "Computer A" || remote.Text != string(v.Data) {
		t.Fatal("wrong source")
	}
	image := picture(t)
	b.Write(image)
	received := check(h, 2)
	check(j, 2)
	if received.Local || received.Device != "Computer B" || received.Kind != "image" {
		t.Fatal("remote PNG")
	}
	before := b.Revision()
	if err := h.historyAction(context.Background(), historyCommand{Action: "copy", ID: local.ID}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(320 * time.Millisecond)
	if !a.has(v) || !b.has(image) || b.Revision() != before {
		t.Fatal("local recall crossed to peer")
	}
	if err := h.historyAction(context.Background(), historyCommand{Action: "share", ID: local.ID}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "explicit send", func() bool { return b.has(v) })
	time.Sleep(250 * time.Millisecond)
	if b.Revision() != before+1 || len(*j.historySnapshot(0, "").Items) != 2 {
		t.Fatal("echo/duplicate")
	}
	execute(t, j, "pause", "")
	waitState(t, h, "reconnecting")
	b.Write(textClip("paused only"))
	if check(j, 3).Text != "paused only" {
		t.Fatal("paused capture")
	}
	execute(t, j, "resume", "")
	waitState(t, h, "connected")
	waitState(t, j, "connected")
	time.Sleep(300 * time.Millisecond)
	if !a.has(v) || len(*h.historySnapshot(0, "").Items) != 2 {
		t.Fatal("backfilled paused copy")
	}
}

func TestHistoryRestart(t *testing.T) {
	b := &memoryBoard{rev: 1, value: textClip("unrecorded")}
	dir := t.TempDir()
	c := newController(dir, "Desktop", defaultPort, b.open)
	stubHistory(t, c)
	if err := c.enableHistory(true); err != nil {
		t.Fatal(err)
	}
	b.Write(textClip("saved"))
	eventually(t, "initial history", func() bool { return len(*c.historySnapshot(0, "").Items) == 1 })
	c.hist.mu.Lock()
	c.hist.stop()
	c.hist.mu.Unlock()

	// Simulate the next process with the test key already injected.
	b.Write(textClip("copied while app was quit"))
	n := &controller{dir: dir, open: b.open, hist: newHistory(dir), st: status{Name: "Desktop", State: "idle"}}
	stubHistory(t, n)
	n.restoreHistory()
	time.Sleep(250 * time.Millisecond)
	s := n.historySnapshot(0, "")
	if !s.Enabled || len(*s.Items) != 1 || (*s.Items)[0].Text != "saved" {
		t.Fatal("did not restore history safely")
	}
	b.Write(textClip("after restart"))
	eventually(t, "automatic recording after relaunch", func() bool { return len(*n.historySnapshot(0, "").Items) == 2 })
}
