package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type historyCommand struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Query  string `json:"query"`
	Value  bool   `json:"value"`
	Limit  int    `json:"limit"`
}
type historyState struct {
	Enabled     bool           `json:"enabled"`
	Limit       int            `json:"limit"`
	Connected   bool           `json:"connected"`
	Version     uint64         `json:"version"`
	Error       string         `json:"error"`
	NeedsAccess bool           `json:"needsAccess,omitempty"`
	Items       *[]historyItem `json:"items,omitempty"`
}
type recallRequest struct {
	ctx  context.Context
	v    clip
	send bool
	done chan error
}

var (
	errRecallSession   = errors.New("连接状态已变化，请重试。")
	errRecallClipboard = errors.New("无法写入本机剪贴板。")
	errHistoryCommand  = errors.New("历史操作或参数无效。")
)

func (h *historyStore) skip(rev uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last = rev
}

func (c *controller) recallItem(ctx context.Context, v clip, send bool) error {
	c.mu.Lock()
	ch := c.recall
	c.mu.Unlock()
	if ch != nil {
		// Use the active session's locked OS thread. A new session gets its
		// own unbuffered channel, so a delayed request can never switch peers.
		req := recallRequest{ctx, v, send, make(chan error, 1)}
		select {
		case ch <- req:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
			return errRecallSession
		}
		select {
		case err := <-req.done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if send {
		return errRecallSession
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	b, err := c.open()
	if err != nil {
		return errRecallClipboard
	}
	defer b.Close()
	// Native writes carry the same do-not-forward flag as a received item.
	c.hist.mu.Lock()
	defer c.hist.mu.Unlock()
	rev, err := b.Write(v)
	if err != nil {
		return errRecallClipboard
	}
	c.hist.last = rev
	return nil
}
func (h *historyStore) item(id string) (clip, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.load(false); err != nil {
		return clip{}, err
	}
	return h.lookup(id)
}

func (c *controller) historyAction(ctx context.Context, cmd historyCommand) error {
	h := c.hist
	switch cmd.Action {
	case "enable":
		return c.enableHistory(true)
	case "disable":
		return h.disable()
	case "copy", "share":
		v, err := h.item(cmd.ID)
		if err != nil {
			return err
		}
		return c.recallItem(ctx, v, cmd.Action == "share")
	case "search":
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.load(false); err != nil {
		return err
	}
	next := historyIndex{Limit: h.data.Limit, Items: slices.Clone(h.data.Items)}
	switch cmd.Action {
	case "limit":
		if !validLimit(cmd.Limit) {
			return errHistoryCommand
		}
		next.Limit = cmd.Limit
		if h.box == nil {
			// The user may adjust retention before opting in. A number alone
			// requires neither a keychain entry nor access to the clipboard.
			if os.MkdirAll(h.dir, 0700) != nil || atomicWrite(h.path("limit"), []byte(strconv.Itoa(next.Limit))) != nil {
				return errHistoryWrite
			}
			h.data = next
			h.version++
			return nil
		}
		trimHistory(&next)
	case "clear":
		if h.box == nil {
			return nil
		}
		next.Items = nil
	case "delete", "favorite", "pin":
		i := slices.IndexFunc(next.Items, func(e historyEntry) bool { return e.ID == cmd.ID })
		if i < 0 {
			return errHistoryMissing
		}
		switch cmd.Action {
		case "delete":
			next.Items = slices.Delete(next.Items, i, i+1)
		case "favorite":
			next.Items[i].Favorite = cmd.Value
		case "pin":
			next.Items[i].Pinned = cmd.Value
		}
	default:
		return errHistoryCommand
	}
	return h.commit(next)
}

func (c *controller) historySnapshot(known uint64, query string) historyState {
	c.mu.Lock()
	connected := c.recall != nil
	c.mu.Unlock()
	h := c.hist
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.load(false)
	s := historyState{Enabled: h.watch != nil, Limit: h.data.Limit, Connected: connected, Version: h.version, Error: h.problem}
	if err != nil {
		s.Error = err.Error()
		var prompt *historyAccessPrompt
		s.NeedsAccess = errors.As(err, &prompt)
	}
	if known == h.version {
		return s
	}
	items := make([]historyItem, 0, len(h.data.Items))
	query = strings.ToLower(strings.TrimSpace(query))
	for _, e := range h.data.Items {
		if query != "" && !strings.Contains(strings.ToLower(e.Device), query) && !strings.Contains(strings.ToLower(e.Text), query) {
			if e.Kind != "text" || len(e.Text) == e.Size {
				continue
			}
			v, err := h.lookup(e.ID)
			if err != nil {
				s.Error = err.Error()
				continue
			}
			if !strings.Contains(strings.ToLower(string(v.Data)), query) {
				continue
			}
		}
		items = append(items, e.historyItem)
	}
	slices.SortStableFunc(items, func(a, b historyItem) int {
		if a.Pinned == b.Pinned {
			return 0
		}
		if a.Pinned {
			return -1
		}
		return 1
	})
	s.Items = &items
	return s
}

// Bound concurrent full-size decodes, even when a tab expands many previews.
var thumbSlot = make(chan struct{}, 1)

func thumbnail(data []byte) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errHistoryRead
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if max(w, h) <= 144 {
		return data, nil
	}
	dw, dh := max(1, 144*w/max(w, h)), max(1, 144*h/max(w, h))
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			dst.Set(x, y, src.At(b.Min.X+(2*x+1)*w/(2*dw), b.Min.Y+(2*y+1)*h/(2*dh)))
		}
	}
	var out bytes.Buffer
	if png.Encode(&out, dst) != nil {
		return nil, errHistoryRead
	}
	return out.Bytes(), nil
}

func (c *controller) historyHTTP(w http.ResponseWriter, r *http.Request) {
	reply := json.NewEncoder(w)
	fail := func(code int, err error) {
		w.WriteHeader(code)
		reply.Encode(map[string]string{"error": err.Error()})
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/history/item/"); ok {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		if !validID(id) {
			fail(404, errHistoryMissing)
			return
		}
		small := r.URL.Query().Get("thumb") == "1"
		if small {
			select {
			case thumbSlot <- struct{}{}:
				defer func() { <-thumbSlot }()
			case <-r.Context().Done():
				return
			}
		}
		v, err := c.hist.item(id)
		if err != nil {
			fail(404, err)
			return
		}
		if v.Kind == kindPNG {
			if small {
				v.Data, err = thumbnail(v.Data)
				if err != nil {
					fail(400, err)
					return
				}
			}
			w.Header().Set("Content-Type", "image/png")
		} else {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		w.Write(v.Data)
		return
	}
	switch r.Method {
	case http.MethodGet:
		version, _ := strconv.ParseUint(r.URL.Query().Get("version"), 10, 64)
		reply.Encode(c.historySnapshot(version, ""))
	case http.MethodPost:
		var cmd historyCommand
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(raw, &cmd) != nil {
			fail(400, errHistoryCommand)
			return
		}
		if err := c.historyAction(r.Context(), cmd); err != nil {
			fail(400, err)
			return
		}
		reply.Encode(c.historySnapshot(0, cmd.Query))
	default:
		w.WriteHeader(405)
	}
}
