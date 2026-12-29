package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The file extension is negotiated through TLS. Each batch occupies one
// logical clock tick, so a later clipboard change supersedes the entire batch.
const (
	kindOffer byte = 4 + iota
	kindData
	kindFinish
	kindReceipt
)
const (
	chunkBytes     = 256 << 10
	manifestLimit  = 128 << 10
	partialPrefix  = ".partial-"
	transferPrefix = "transfer-"
)
const (
	fileFailed byte = iota
	fileOK
	fileStale
)

type fileInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Use one portable filename component, never a path supplied by a peer.
// Windows device names and alternate data streams are unsafe even on a Mac
// if the user later copies the received file back.
func portableName(s string) bool {
	if s == "" || len(s) > 255 || !utf8.ValidString(s) || strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") ||
		strings.ContainsAny(s, "/\\:*?\"<>|") || strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }) >= 0 {
		return false
	}
	base, _, _ := strings.Cut(s, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(base) > 3 && (base[:3] == "COM" || base[:3] == "LPT") && strings.Contains("0123456789¹²³", base[3:]) && utf8.RuneCountInString(base[3:]) == 1 {
		return false
	}
	return true
}

type fileSender struct {
	stamp                  uint64
	paths                  []string
	stats                  []os.FileInfo
	index                  int
	file                   *os.File
	remaining, total, sent int64
	buf                    []byte
}

func offerFiles(v clip, stamp uint64) (*fileSender, frame, error) {
	paths, err := filePaths(v)
	if err != nil {
		return nil, frame{}, errFileList
	}
	s := &fileSender{stamp: stamp, paths: paths, buf: make([]byte, chunkBytes)}
	manifest := make([]fileInfo, len(paths))
	for i, p := range paths {
		fi, e := os.Lstat(p)
		if e != nil {
			return nil, frame{}, errors.New("无法访问文件，请检查本机读取权限")
		}
		if !fi.Mode().IsRegular() || !regularSource(fi) || !localVolume(p) {
			return nil, frame{}, errors.New("仅支持普通本地文件，文件夹请先压缩")
		}
		if fi.Size() < 0 || fi.Size() > maxBatchBytes-s.total {
			return nil, frame{}, errors.New("单次文件总大小不能超过 512 MiB")
		}
		if !portableName(fi.Name()) {
			return nil, frame{}, errors.New("包含不兼容的文件名，请重命名后再复制")
		}
		s.stats = append(s.stats, fi)
		s.total += fi.Size()
		manifest[i] = fileInfo{fi.Name(), fi.Size()}
	}
	data, err := json.Marshal(manifest)
	if err != nil || len(data) > manifestLimit {
		return nil, frame{}, errFileList
	}
	return s, frame{clip{kindOffer, data}, stamp}, nil
}
func (s *fileSender) close() {
	if s != nil && s.file != nil {
		s.file.Close()
		s.file = nil
	}
}
func (s *fileSender) unchanged() bool {
	fi, err := s.file.Stat()
	before := s.stats[s.index]
	return err == nil && fi.Mode().IsRegular() && os.SameFile(fi, before) && fi.Size() == before.Size() && fi.ModTime().Equal(before.ModTime())
}

// Only one buffer is live per sender. No user paths appear in network frames,
// the event log or clipboard history. Finish only an unchanged snapshot.
func (s *fileSender) next() frame {
	fail := frame{clip{kindFinish, []byte{0}}, s.stamp}
	for s.index < len(s.paths) {
		if s.file == nil {
			fi, err := os.Lstat(s.paths[s.index])
			if err != nil || !fi.Mode().IsRegular() || !regularSource(fi) || !os.SameFile(fi, s.stats[s.index]) {
				return fail
			}
			s.file, err = openSource(s.paths[s.index])
			if err != nil || !s.unchanged() {
				return fail
			}
			s.remaining = fi.Size()
		}
		if s.remaining == 0 {
			if !s.unchanged() {
				return fail
			}
			s.close()
			s.index++
			continue
		}
		buf := s.buf[:min(int64(len(s.buf)), s.remaining)]
		if _, err := io.ReadFull(s.file, buf); err != nil {
			return fail
		}
		s.remaining -= int64(len(buf))
		s.sent += int64(len(buf))
		return frame{clip{kindData, buf}, s.stamp}
	}
	return frame{clip{kindFinish, []byte{1}}, s.stamp}
}

type fileReceiver struct {
	stamp                      uint64
	dir                        string
	paths                      []string
	entries                    []fileInfo
	file                       *os.File
	index                      int
	received, total, remaining int64
	result                     byte
}

func newReceiver(root string, offer frame) (*fileReceiver, error) {
	r := &fileReceiver{stamp: offer.stamp, result: fileOK}
	if !utf8.Valid(offer.Data) || json.Unmarshal(offer.Data, &r.entries) != nil || len(r.entries) < 1 || len(r.entries) > maxFileItems {
		return nil, errFrame
	}
	for _, e := range r.entries {
		if !portableName(e.Name) || e.Size < 0 || e.Size > maxBatchBytes-r.total {
			return nil, errFrame
		}
		r.total += e.Size
	}
	if os.MkdirAll(root, 0700) != nil {
		r.result = fileFailed
		return r, nil
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() || !regularSource(fi) {
		r.result = fileFailed
		return r, nil
	}
	r.dir, err = os.MkdirTemp(root, partialPrefix)
	if err != nil {
		r.result = fileFailed
	}
	return r, nil
}

func (r *fileReceiver) discard() {
	if r == nil {
		return
	}
	if r.file != nil {
		r.file.Close()
		r.file = nil
	}
	if r.dir != "" {
		os.RemoveAll(r.dir)
		r.dir = ""
	}
}
func (r *fileReceiver) fail() {
	r.discard()
	r.result = fileFailed
}

// A fresh private directory and exclusive creation handle same-name files,
// including collisions after case folding or Unicode normalization.
func (r *fileReceiver) openNext() error {
	name := r.entries[r.index].Name
	for suffix := 1; suffix <= maxFileItems; suffix++ {
		n := name
		if suffix > 1 {
			ext := filepath.Ext(name)
			n = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), suffix, ext)
		}
		path := filepath.Join(r.dir, n)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		r.paths = append(r.paths, path)
		r.file = f
		r.remaining = r.entries[r.index].Size
		return nil
	}
	return os.ErrExist
}
func (r *fileReceiver) consume(data []byte) error {
	if int64(len(data)) > r.total-r.received {
		return errFrame
	}
	r.received += int64(len(data))
	if r.result != fileOK {
		return nil
	}
	for r.index < len(r.entries) {
		if r.file == nil && r.openNext() != nil {
			r.fail()
			return nil
		}
		if r.remaining > 0 {
			if len(data) == 0 {
				break
			}
			n := min(int64(len(data)), r.remaining)
			if _, err := r.file.Write(data[:n]); err != nil {
				r.fail()
				return nil
			}
			data = data[n:]
			r.remaining -= n
		}
		if r.remaining == 0 {
			err := r.file.Close()
			r.file = nil
			if err != nil || markReceived(r.paths[r.index]) != nil {
				r.fail()
				return nil
			}
			r.index++
		}
	}
	return nil
}
func (r *fileReceiver) finish() (clip, error) {
	if r.received != r.total || r.result != fileOK {
		return clip{}, errFrame
	}
	// Materialize an all-empty selection even when there are no data frames.
	if err := r.consume(nil); err != nil || r.index != len(r.entries) || r.result != fileOK {
		return clip{}, errFrame
	}
	return fileClip(r.paths)
}

// Promote a complete selection only after the clipboard owner has checked
// for a more recent copy. Keep discard() pointed at the right directory
// both on failure here and if the eventual pasteboard write fails.
func (r *fileReceiver) publish() (clip, error) {
	id, ok := cacheID(filepath.Base(r.dir), partialPrefix)
	if !ok || r.result != fileOK || r.file != nil || r.received != r.total || r.index != len(r.entries) || len(r.paths) != r.index {
		return clip{}, errFrame
	}
	dir := filepath.Join(filepath.Dir(r.dir), transferPrefix+id)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = os.ErrExist
		}
		return clip{}, err
	}
	paths := make([]string, len(r.paths))
	for i, path := range r.paths {
		paths[i] = filepath.Join(dir, filepath.Base(path))
	}
	v, err := fileClip(paths)
	if err != nil {
		return clip{}, err
	}
	if err := os.Rename(r.dir, dir); err != nil {
		return clip{}, err
	}
	r.dir, r.paths = dir, paths
	return v, nil
}

func cacheID(name, prefix string) (string, bool) {
	id, ok := strings.CutPrefix(name, prefix)
	return id, ok && id != "" && strings.Trim(id, "0123456789") == ""
}

type cachedBatch struct {
	path  string
	stamp time.Time
	size  int64
}

func cachedBatches(root, prefix string) []cachedBatch {
	dir, err := os.Lstat(root)
	if err != nil || !dir.IsDir() || !regularSource(dir) {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var batches []cachedBatch
	for _, entry := range entries {
		if _, ok := cacheID(entry.Name(), prefix); !ok || !entry.IsDir() {
			continue
		}
		fi, err := entry.Info()
		if err != nil || !fi.IsDir() || !regularSource(fi) {
			continue
		}
		batches = append(batches, cachedBatch{path: filepath.Join(root, entry.Name()), stamp: fi.ModTime()})
	}
	return batches
}

// Called once at startup, while holding the exclusive helper lock and
// before any receive goroutines are started.
func cleanInterrupted(root string) {
	for _, b := range cachedBatches(root, partialPrefix) {
		os.RemoveAll(b.path)
	}
}

// Only published deliveries count toward retention limits. A queued batch
// may already be complete but still waiting for the clipboard owner.
func pruneFiles(root, keep string, now time.Time) {
	batches := cachedBatches(root, transferPrefix)
	for i := range batches {
		b := &batches[i]
		files, err := os.ReadDir(b.path)
		if err != nil {
			continue
		}
		for _, f := range files {
			if st, err := f.Info(); err == nil {
				b.size += st.Size()
			}
		}
	}
	sort.Slice(batches, func(i, j int) bool {
		if batches[i].path == keep || batches[j].path == keep {
			return batches[i].path == keep && batches[j].path != keep
		}
		return batches[i].stamp.After(batches[j].stamp)
	})
	var used int64
	for i, b := range batches {
		if b.path != keep && (i >= 32 || used+b.size > 2*maxBatchBytes || now.Sub(b.stamp) > 24*time.Hour) {
			os.RemoveAll(b.path)
		} else {
			used += b.size
		}
	}
}
