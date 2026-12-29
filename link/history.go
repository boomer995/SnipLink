package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const historyCapacity = 64 << 20
const indexFile = "index.bin"

var (
	errHistoryRead    = errors.New("无法读取本机历史，文件可能已损坏。请检查目录和密钥权限。")
	errHistoryWrite   = errors.New("无法保存历史，请检查本机目录权限及剩余空间。")
	errHistoryMissing = errors.New("记录已删除或不存在。")
	errHistoryPending = errors.New("正在等待系统授权读取原有历史密钥。")
)

// The key provider can offer a single, read-only retry for an existing
// catalog. Only a user-initiated enable action may invoke it.
type historyAccessPrompt struct {
	retry func() ([]byte, error)
}

func (*historyAccessPrompt) Error() string {
	return "新版 SnipLink 需要读取原有历史密钥。点「开启历史记录」或打开「记录新内容」，按系统提示允许访问登录钥匙串。"
}

// Each item and the catalog have separate nonces and authenticated names.
// No preview, device name, time or content hash is stored in plaintext.
type historyItem struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Device   string `json:"device"`
	Local    bool   `json:"local"`
	Time     int64  `json:"time"`
	Favorite bool   `json:"favorite"`
	Pinned   bool   `json:"pinned"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}
type historyEntry struct {
	historyItem
	Size int
	Hash [32]byte
}
type historyIndex struct {
	Limit int
	Items []historyEntry // newest first, independent of the presentation order
}
type historyStore struct {
	mu          sync.Mutex
	dir         string
	key         func(string, bool) ([]byte, error)
	box         cipher.AEAD
	authorizing bool
	data        historyIndex
	version     uint64
	problem     string
	watch       chan struct{}
	last        uint64
}

func newHistory(dir string) *historyStore {
	h := &historyStore{dir: filepath.Join(dir, "history"), key: historyKey, version: 1, data: historyIndex{Limit: 100}}
	if b, err := os.ReadFile(h.path("limit")); err == nil {
		if n, err := strconv.Atoi(string(b)); err == nil && validLimit(n) {
			h.data.Limit = n
		}
	}
	return h
}
func (h *historyStore) path(name string) string { return filepath.Join(h.dir, name) }
func (h *historyStore) optedIn() bool {
	b, err := os.ReadFile(h.path("enabled"))
	return err == nil && string(b) == "1"
}

func validLimit(n int) bool { return n == 20 || n == 50 || n == 100 || n == 200 || n == 500 }
func validID(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func (h *historyStore) read(name string, limit int) ([]byte, error) {
	f, err := os.Open(h.path(name))
	if err != nil {
		return nil, errHistoryRead
	}
	defer f.Close()
	n := int64(limit + h.box.Overhead())
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > n || info.Size() < int64(h.box.Overhead()) {
		return nil, errHistoryRead
	}
	encrypted := make([]byte, int(info.Size()))
	if _, err = io.ReadFull(f, encrypted); err != nil {
		return nil, errHistoryRead
	}
	raw, err := h.box.Open(nil, nil, encrypted, []byte("sniplink-history-v1/"+name))
	if err != nil {
		return nil, errHistoryRead
	}
	return raw, nil
}
func (h *historyStore) write(name string, raw []byte) error {
	enc := h.box.Seal(nil, nil, raw, []byte("sniplink-history-v1/"+name))
	if atomicWrite(h.path(name), enc) != nil {
		return errHistoryWrite
	}
	return nil
}

// With no opt-in or existing catalog, even opening the panel must never
// provision a key, read the clipboard, or create any history files.
func (h *historyStore) load(create bool) error {
	if h.authorizing {
		return errHistoryPending
	}
	if h.box != nil {
		return nil
	}
	_, err := os.Stat(h.path(indexFile))
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return errHistoryRead
	}
	if fresh && !create {
		return nil
	}
	if fresh {
		if os.MkdirAll(h.dir, 0700) != nil {
			return errHistoryWrite
		}
		files, e := os.ReadDir(h.dir)
		if e != nil {
			return errHistoryRead
		}
		for _, f := range files {
			if strings.HasSuffix(f.Name(), ".bin") {
				return errHistoryRead
			}
		}
	}
	key, err := h.key(h.dir, fresh)
	if err != nil {
		return err
	}
	defer clear(key)
	return h.openIndex(key, fresh)
}

func (h *historyStore) openIndex(key []byte, fresh bool) error {
	if len(key) != 32 {
		return errHistoryRead
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return errHistoryRead
	}
	h.box, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return errHistoryRead
	}
	if fresh {
		if err = h.commit(h.data); err != nil {
			h.box = nil
			return err
		}
	} else {
		raw, err := h.read(indexFile, 2<<20)
		var data historyIndex
		if err != nil || json.Unmarshal(raw, &data) != nil || !validLimit(data.Limit) || len(data.Items) > data.Limit {
			h.box = nil
			return errHistoryRead
		}
		seen := map[string]bool{}
		total := 0
		for _, e := range data.Items {
			if !validID(e.ID) || seen[e.ID] || e.Size < 1 || e.Size > maxPNG || (e.Kind != "image" && (e.Kind != "text" || e.Size > maxText)) {
				h.box = nil
				return errHistoryRead
			}
			total += e.Size
			seen[e.ID] = true
		}
		if total > historyCapacity {
			h.box = nil
			return errHistoryRead
		}
		h.data = data
		// An interruption between writing a new blob and replacing the catalog,
		// or between a commit and eviction, may leave unreferenced ciphertext.
		files, _ := os.ReadDir(h.dir)
		for _, f := range files {
			if id, ok := strings.CutSuffix(f.Name(), ".bin"); ok && validID(id) && !seen[id] {
				os.Remove(h.path(f.Name()))
			}
		}
	}
	h.version++
	return nil
}

func (h *historyStore) lookup(id string) (clip, error) {
	for _, e := range h.data.Items {
		if e.ID == id {
			b, err := h.read(id+".bin", e.Size)
			if err != nil || len(b) != e.Size || sha256.Sum256(b) != e.Hash {
				return clip{}, errHistoryRead
			}
			v := clip{kindText, b}
			if e.Kind == "image" {
				v.Kind = kindPNG
			}
			if !v.valid() {
				return clip{}, errHistoryRead
			}
			return v, nil
		}
	}
	return clip{}, errHistoryMissing
}
func trimHistory(data *historyIndex) {
	total := 0
	for _, e := range data.Items {
		total += e.Size
	}
	for len(data.Items) > data.Limit || total > historyCapacity {
		last := len(data.Items) - 1
		remove := last
		for i := last; i >= 0; i-- {
			e := data.Items[i]
			if !e.Favorite && !e.Pinned {
				remove = i
				break
			}
		}
		total -= data.Items[remove].Size
		data.Items = slices.Delete(data.Items, remove, remove+1)
	}
}
func (h *historyStore) commit(next historyIndex) error {
	raw, err := json.Marshal(next)
	if err != nil || h.write(indexFile, raw) != nil {
		return errHistoryWrite
	}
	old := h.data.Items
	h.data = next
	h.version++
	h.problem = ""
	keep := map[string]bool{}
	for _, e := range next.Items {
		keep[e.ID] = true
	}
	for _, e := range old {
		if !keep[e.ID] {
			if err := os.Remove(h.path(e.ID + ".bin")); err != nil && !os.IsNotExist(err) {
				h.problem = "有已移除的加密文件未能清理，请检查目录权限。"
			}
		}
	}
	return nil
}
func (h *historyStore) insert(v clip, device string, local bool) error {
	e := historyEntry{historyItem: historyItem{Device: device, Local: local, Time: time.Now().UnixMilli()}, Size: len(v.Data), Hash: sha256.Sum256(v.Data)}
	if v.Kind == kindPNG {
		cfg, err := png.DecodeConfig(bytes.NewReader(v.Data))
		if err != nil {
			return errFrame
		}
		e.Kind, e.Width, e.Height = "image", cfg.Width, cfg.Height
	} else {
		e.Kind = "text"
		end := 0
		for n := 0; n < 400 && end < len(v.Data); n++ {
			_, size := utf8.DecodeRune(v.Data[end:])
			end += size
		}
		e.Text = string(v.Data[:end])
	}
	next := historyIndex{Limit: h.data.Limit, Items: make([]historyEntry, 1, len(h.data.Items)+1)}
	for _, prev := range h.data.Items {
		if prev.Kind == e.Kind && prev.Hash == e.Hash {
			e.ID, e.Pinned, e.Favorite = prev.ID, prev.Pinned, prev.Favorite
		} else {
			next.Items = append(next.Items, prev)
		}
	}
	fresh := e.ID == ""
	if fresh {
		var id [16]byte
		rand.Read(id[:])
		e.ID = hex.EncodeToString(id[:])
	}
	next.Items[0] = e
	trimHistory(&next)
	if len(next.Items) == 0 || next.Items[0].ID != e.ID {
		return errors.New("历史容量已被收藏或置顶占满，请调整上限或移除部分记录。")
	}
	// Recopying identical bytes can also repair a missing or damaged blob.
	if err := h.write(e.ID+".bin", v.Data); err != nil {
		return err
	}
	if err := h.commit(next); err != nil {
		if fresh {
			os.Remove(h.path(e.ID + ".bin"))
		}
		return err
	}
	return nil
}

func (h *historyStore) record(v clip, device string, local bool, rev uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watch == nil || rev == 0 || rev == h.last || !v.valid() {
		return
	}
	h.last = rev
	if err := h.insert(v, device, local); err != nil {
		h.problem = err.Error()
		h.version++
	}
}

func (c *controller) enableHistory(interactive bool) error {
	h := c.hist
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watch != nil {
		return nil
	}
	if err := h.load(true); err != nil {
		var prompt *historyAccessPrompt
		if !interactive || !errors.As(err, &prompt) {
			return err
		}
		// A system dialog can stay open indefinitely. Don't stall clipboard
		// sharing while waiting, or let another tab open a second dialog.
		h.authorizing = true
		h.mu.Unlock()
		key, readErr := prompt.retry()
		h.mu.Lock()
		h.authorizing = false
		defer clear(key)
		if readErr != nil {
			return readErr
		}
		// "Allow once" must work without a second keychain lookup. Never
		// create a replacement catalog during recovery.
		if err := h.openIndex(key, false); err != nil {
			return err
		}
	}
	// Take the baseline before returning success, without reading the old item.
	runtime.LockOSThread()
	b, err := c.open()
	if err == nil {
		h.last = b.Revision()
		b.Close()
	}
	runtime.UnlockOSThread()
	if err != nil {
		return errors.New("无法打开本机剪贴板。")
	}
	if !h.optedIn() && atomicWrite(h.path("enabled"), []byte("1")) != nil {
		return errHistoryWrite
	}
	h.watch = make(chan struct{})
	h.problem = ""
	h.version++
	go c.watchHistory(h.watch)
	return nil
}
func (h *historyStore) stop() {
	if h.watch != nil {
		close(h.watch)
		h.watch = nil
	}
}
func (h *historyStore) disable() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.authorizing {
		return errHistoryPending
	}
	h.stop()
	h.version++
	if err := os.Remove(h.path("enabled")); err != nil && !os.IsNotExist(err) {
		return errHistoryWrite
	}
	return nil
}
func (c *controller) restoreHistory() {
	if c.hist.optedIn() {
		if err := c.enableHistory(false); err != nil {
			c.hist.mu.Lock()
			// If the key cannot be opened, the UI shows recording as off.
			// Prevent a later restart from silently resuming it.
			os.Remove(c.hist.path("enabled"))
			c.hist.problem = err.Error()
			c.hist.mu.Unlock()
		}
	}
}

// While sharing is active the network loop already has the exact bytes,
// revision and source. Only read independently on an offline/paused device.
func (c *controller) watchHistory(stop chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	b, err := c.open()
	if err != nil {
		c.hist.mu.Lock()
		if c.hist.watch == stop {
			c.hist.stop()
			c.hist.problem = "无法打开本机剪贴板，请重新开启记录。"
			c.hist.version++
		}
		c.hist.mu.Unlock()
		return
	}
	defer b.Close()
	timer := time.NewTicker(120 * time.Millisecond)
	defer timer.Stop()
	retries := 0
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
			c.mu.Lock()
			online, name := c.st.State == "connected", c.st.Name
			c.mu.Unlock()
			if online {
				continue
			}
			h := c.hist
			h.mu.Lock()
			if h.watch != stop {
				h.mu.Unlock()
				return
			}
			rev := b.Revision()
			if rev != 0 && rev != h.last {
				v, err := b.Read()
				if b.Revision() == rev {
					if err != nil && retries < 2 {
						retries++
					} else {
						retries = 0
						h.last = rev
						if err == nil && v.valid() {
							if e := h.insert(v, name, true); e != nil {
								h.problem = e.Error()
								h.version++
							}
						}
					}
				}
			}
			h.mu.Unlock()
		}
	}
}
