package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFileCachePublish(t *testing.T) {
	root := t.TempDir()
	v := makeSelection(t, []byte("file"), nil)
	_, offer, err := offerFiles(v, 1)
	if err != nil {
		t.Fatal(err)
	}
	r, err := newReceiver(root, offer)
	if err != nil || r.result != fileOK || !strings.HasPrefix(filepath.Base(r.dir), ".partial-") {
		t.Fatalf("failed to stage: %v", err)
	}
	defer r.discard()
	if err := r.consume([]byte("fi")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.publish(); err == nil {
		t.Fatal("published incomplete files")
	}
	if err := r.consume([]byte("le")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.finish(); err != nil {
		t.Fatal(err)
	}
	staged := r.dir
	pruneFiles(root, "", time.Now().Add(48*time.Hour))
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("pruned pending batch: %v", err)
	}
	published, err := r.publish()
	if err != nil {
		t.Fatal(err)
	}
	dir := r.dir
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(filepath.Base(dir), "transfer-") {
		t.Fatal("batch directory was not promoted")
	}
	cleanInterrupted(root)
	paths, err := filePaths(published)
	if err != nil || len(paths) != 2 || !slices.Equal(paths, r.paths) {
		t.Fatalf("stale clipboard references: %v", err)
	}
	for i, want := range []string{"file", ""} {
		data, err := os.ReadFile(paths[i])
		if err != nil || filepath.Dir(paths[i]) != dir || string(data) != want {
			t.Fatalf("published file %d: %v", i, err)
		}
	}
	if _, err := r.publish(); err == nil {
		t.Fatal("published a second time")
	}
	r.discard() // A failed clipboard write must also remove the published copy.
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published batch not discarded")
	}
}

func TestFileCachePublishCollision(t *testing.T) {
	root := t.TempDir()
	_, offer, err := offerFiles(makeSelection(t, nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	r, err := newReceiver(root, offer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.finish(); err != nil {
		t.Fatal(err)
	}
	staged := r.dir
	existing := filepath.Join(root, "transfer-"+strings.TrimPrefix(filepath.Base(staged), ".partial-"))
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.publish(); err == nil || r.dir != staged {
		t.Fatal("collision did not preserve the previous delivery")
	}
	r.discard()
	if _, err := os.Stat(existing); err != nil {
		t.Fatal("discard removed the previous delivery")
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("discard left interrupted data")
	}
}

func TestFileCacheCleanInterrupted(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	for _, name := range []string{".partial-123", ".partial-", ".partial-4a", "transfer-5", "other"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".partial-123", "data"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".partial-456"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Symlinks can require developer mode on Windows.
	linked := os.Symlink(outside, filepath.Join(root, ".partial-789")) == nil
	cleanInterrupted(root)
	if _, err := os.Stat(filepath.Join(root, ".partial-123")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("interrupted directory not removed")
	}
	for _, name := range []string{".partial-", ".partial-4a", ".partial-456", "transfer-5", "other"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("removed unrelated entry %q: %v", name, err)
		}
	}
	if linked {
		if _, err := os.Stat(filepath.Join(root, ".partial-789")); err != nil {
			t.Fatal("removed indirect directory")
		}
	}
}
