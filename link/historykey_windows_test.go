package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Stand-in for DPAPI: only an opaque fixture identifier reaches disk.
func TestHistoryDPAPIOptIn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.key")
	var stored []byte
	writes := 0
	seal := func(key []byte) ([]byte, error) {
		writes++
		stored = bytes.Clone(key)
		return []byte("wrapped"), nil
	}
	open := func(blob []byte) ([]byte, error) {
		if string(blob) != "wrapped" {
			return nil, errors.New("denied")
		}
		return bytes.Clone(stored), nil
	}
	if key, err := dpapiHistoryKey(dir, false, seal, open); key != nil || err == nil || writes != 0 {
		t.Fatal("read-only lookup created key")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unexpected file")
	}
	first, err := dpapiHistoryKey(dir, true, seal, open)
	if err != nil || len(first) != 32 || bytes.Equal(first, make([]byte, 32)) {
		t.Fatal("opt-in failed")
	}
	if blob, err := os.ReadFile(path); err != nil || string(blob) != "wrapped" {
		t.Fatal("unexpected key file")
	}
	for _, create := range []bool{false, true} {
		again, err := dpapiHistoryKey(dir, create, seal, open)
		if err != nil || !bytes.Equal(again, first) || writes != 1 {
			t.Fatal("key changed")
		}
	}
	for _, bad := range [][]byte{nil, []byte("protected elsewhere"), make([]byte, 16385)} {
		if err := os.WriteFile(path, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if k, err := dpapiHistoryKey(dir, true, seal, open); k != nil || err == nil || writes != 1 {
			t.Fatal("replaced inaccessible key")
		}
	}
}
