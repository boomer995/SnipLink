package main

import (
	"bytes"
	"strings"
	"testing"
)

// Stub the entire Security.framework boundary; tests never inspect, create,
// update or unlock any item in the tester's login keychain.
func TestHistoryLoginOptIn(t *testing.T) {
	items := make(map[string][]byte)
	adds := 0
	access := func(account string, key []byte, add bool) int {
		if len(account) != 64 || strings.Contains(account, "/") {
			t.Fatal("unexpected account identifier")
		}
		if add {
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
		key, err := loginHistoryKey("/synthetic", true, func(_ string, k []byte, add bool) int {
			if add {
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
		key, err := loginHistoryKey("/synthetic", true, func(_ string, k []byte, add bool) int {
			calls++
			if calls == 1 && !add {
				return historyMissing
			}
			if calls == 2 && add {
				return result
			}
			return historyDenied
		})
		if err == nil || key != nil || calls != 3 {
			t.Fatal("used candidate key after denied readback")
		}
	}
}
