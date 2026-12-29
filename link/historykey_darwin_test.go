package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// Stub the entire Security.framework boundary; tests never inspect, create,
// update or unlock any item in the tester's login keychain.
func TestHistoryLoginOptIn(t *testing.T) {
	items := make(map[string][]byte)
	adds := 0
	access := func(account string, key []byte, op int) int {
		if len(account) != 64 || strings.Contains(account, "/") {
			t.Fatal("unexpected account identifier")
		}
		if op == loginAdd {
			adds++
			items[account] = bytes.Clone(key)
			return 0
		}
		if value, ok := items[account]; ok {
			copy(key, value)
			return 0
		}
		return historyMissing
	}
	const dir = "/synthetic/profile"
	if key, err := loginHistoryKey(dir, false, access); err == nil || key != nil || adds != 0 {
		t.Fatal("read-only lookup created key")
	}
	first, err := loginHistoryKey(dir, true, access)
	if err != nil || len(first) != 32 || bytes.Equal(first, make([]byte, 32)) || adds != 1 {
		t.Fatal("first opt-in failed")
	}
	for _, create := range []bool{false, true} {
		again, err := loginHistoryKey(dir+"/.", create, access)
		if err != nil || !bytes.Equal(first, again) || adds != 1 {
			t.Fatal("key changed")
		}
	}
	if key, err := loginHistoryKey(dir+"-other", false, access); key != nil || err == nil || adds != 1 {
		t.Fatal("profiles reused one key")
	}
}

func TestHistoryLoginAccessErrors(t *testing.T) {
	for _, status := range []int{historyLocked, historyDenied, -1} {
		key, err := loginHistoryKey("/synthetic", true, func(_ string, k []byte, op int) int {
			if op == loginAdd {
				t.Fatal("replaced inaccessible key")
			}
			return status
		})
		if err == nil || key != nil {
			t.Fatal("unexpected key fallback")
		}
	}
	for _, result := range []int{0, historyDuplicate} {
		calls := 0
		key, err := loginHistoryKey("/synthetic", true, func(_ string, k []byte, op int) int {
			calls++
			if calls == 1 && op == loginRead {
				return historyMissing
			}
			if calls == 2 && op == loginAdd {
				return result
			}
			return historyDenied
		})
		if err == nil || key != nil || calls != 3 {
			t.Fatal("used candidate key after denied readback")
		}
	}
}

func TestHistoryLoginUpgrade(t *testing.T) {
	root := t.TempDir()
	old := fixtureHistory(root, 9)
	if err := old.load(true); err != nil {
		t.Fatal(err)
	}
	if err := old.insert(textClip("previous entry"), "fixture", true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old.path("enabled"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := os.ReadFile(old.path(indexFile))
	if err != nil {
		t.Fatal(err)
	}
	board := &memoryBoard{rev: 1}
	h := newHistory(root)
	c := &controller{dir: root, hist: h, open: board.open}
	defer h.disable()
	var account string
	var retryBuffer []byte
	prompts, decision := 0, historyCanceled
	h.key = func(dir string, create bool) ([]byte, error) {
		if create {
			t.Fatal("attempt to create a new key for an existing catalog")
		}
		return loginHistoryKey(dir, create, func(id string, buf []byte, op int) int {
			if account == "" {
				account = id
			}
			if id == "" || id != account {
				t.Fatal("authorization changed keychain account")
			}
			switch op {
			case loginRead:
				return historyDenied
			case loginAuthorize:
				prompts++
				// A second open tab or an incoming clipboard update must
				// never block behind the native dialog or open another one.
				if !h.mu.TryLock() {
					t.Fatal("history mutex held during authorization")
				}
				pending := h.load(false)
				h.mu.Unlock()
				if !errors.Is(pending, errHistoryPending) {
					t.Fatal("second request bypassed the pending dialog")
				}
				retryBuffer = buf
				copy(buf, bytes.Repeat([]byte{9}, 32))
				return decision
			default:
				t.Fatal("attempt to add or replace an old key")
				return -1
			}
		})
	}
	c.restoreHistory()
	s := c.historySnapshot(0, "previous")
	if s.Enabled || !s.NeedsAccess || !strings.Contains(s.Error, "开启历史记录") || len(*s.Items) != 0 {
		t.Fatal("missing guidance on denied automatic restore")
	}
	if _, err := h.item(old.data.Items[0].ID); err == nil || prompts != 0 {
		t.Fatal("background restore, search or preview prompted or exposed an entry")
	}
	enable := func() error {
		return c.historyAction(context.Background(), historyCommand{Action: "enable"})
	}
	for i, result := range []int{historyCanceled, historyDenied, historyMissing} {
		decision = result
		if enable() == nil || prompts != i+1 || h.optedIn() || h.watch != nil || h.box != nil {
			t.Fatal("failed prompt resumed recording or retried unexpectedly")
		}
		if !bytes.Equal(retryBuffer, make([]byte, 32)) {
			t.Fatal("uncleared denied key buffer")
		}
		if now, err := os.ReadFile(old.path(indexFile)); err != nil || !bytes.Equal(catalog, now) {
			t.Fatal("denied authorization changed the catalog")
		}
	}
	decision = 0
	if err := enable(); err != nil {
		t.Fatal(err)
	}
	s = c.historySnapshot(0, "")
	if prompts != 4 || !s.Enabled || !h.optedIn() || s.NeedsAccess || s.Error != "" ||
		len(*s.Items) != 1 || (*s.Items)[0].Text != "previous entry" ||
		!bytes.Equal(retryBuffer, make([]byte, 32)) {
		t.Fatal("one-time authorization failed to recover original history")
	}
}

func TestHistoryLoginNoPromptForOtherFailures(t *testing.T) {
	for _, status := range []int{historyMissing, historyLocked, historyCanceled, -1} {
		key, err := loginHistoryKey("/synthetic", false, func(_ string, _ []byte, op int) int {
			if op != loginRead {
				t.Fatal("non-ACL error triggered a prompt or write")
			}
			return status
		})
		var prompt *historyAccessPrompt
		if key != nil || err == nil || errors.As(err, &prompt) {
			t.Fatal("unexpected prompt or key after a non-ACL error")
		}
	}
}
