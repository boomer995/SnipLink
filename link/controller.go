package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

// The pairing file is separate from opt-in local history.
type pairing struct {
	Seed                     []byte
	Pin, Address, Peer, Role string
	Paused, NoFiles          bool
}

type status struct {
	Devices      []device `json:"devices"`
	Entered      bool     `json:"entered"`
	State        string   `json:"state"`
	Name         string   `json:"name"`
	Addresses    []string `json:"addresses"`
	Peer         string   `json:"peer"`
	Address      string   `json:"address"`
	Role         string   `json:"role"`
	Code         string   `json:"code"`
	Error        string   `json:"error"`
	Last         string   `json:"last"`
	Paired       bool     `json:"paired"`
	FilesEnabled bool     `json:"filesEnabled"`
	FileMode     string   `json:"fileMode"`
}
type command struct {
	Action  string `json:"action"`
	Address string `json:"address"`
	Code    string `json:"code"`
}

type controller struct {
	mu           sync.Mutex
	dir          string
	fileRoot     string
	port         int
	bind         net.IP
	lastVisit    time.Time
	discoveryErr string
	open         func() (clipboard, error)
	st           status
	pair         pairing
	current      *attempt
	hist         *historyStore
	recall       chan recallRequest
}
type attempt struct {
	ctx           context.Context
	cancel        context.CancelFunc
	approved      chan string
	discoveryStop context.CancelFunc
}

func cleanName(name string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, name)
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 128 {
		return "设备"
	}
	return s
}

func localIPv4() []string {
	result := []string{}
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		if a, ok := addr.(*net.IPNet); ok && a.IP.To4() != nil && a.IP.IsPrivate() {
			result = append(result, a.IP.String())
		}
	}
	return result
}
func privateIP(s string) bool {
	ip, err := netip.ParseAddr(s)
	return err == nil && ip.Is4() && ip.IsPrivate()
}

func newController(dir, name string, port int, open func() (clipboard, error)) *controller {
	return controllerWithCache(dir, filepath.Join(dir, "ReceivedFiles"), name, port, open)
}
func controllerWithCache(dir, fileRoot, name string, port int, open func() (clipboard, error)) *controller {
	c := &controller{dir: dir, fileRoot: fileRoot, port: port, open: open, st: status{Name: cleanName(name), State: "idle"}}
	c.hist = newHistory(dir)
	defer c.restoreHistory()
	b, err := os.ReadFile(c.path())
	if errors.Is(err, os.ErrNotExist) {
		return c
	}
	if err == nil {
		b, err = unprotect(b)
	}
	var p pairing
	if err != nil || json.Unmarshal(b, &p) != nil || len(p.Seed) != ed25519.SeedSize || len(p.Pin) != 64 ||
		(p.Role != "join" && p.Role != "host") || (p.Role == "join" && !privateIP(p.Address) && p.Address != "127.0.0.1") {
		c.st.Error = "无法读取本机配对信息，请重新配对。"
		return c
	}
	c.pair = p
	c.st.Peer = p.Peer
	c.st.Role = p.Role
	c.st.Address = p.Address
	c.st.Paired = true
	c.st.State = "paused"
	if !p.Paused {
		c.mu.Lock()
		c.startLocked()
		c.mu.Unlock()
	}
	return c
}

func (c *controller) path() string { return filepath.Join(c.dir, "pairing.dat") }

func atomicWrite(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sniplink-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func (c *controller) saveLocked(p pairing) error {
	b, err := json.Marshal(p)
	if err == nil {
		b, err = protect(b)
	}
	if err == nil {
		err = atomicWrite(c.path(), b)
	}
	if err != nil {
		return errors.New("无法保存设备设置，请检查本机用户目录是否可写。")
	}
	c.pair = p
	return nil
}
func (c *controller) snapshot() status {
	c.mu.Lock()
	s := c.st
	s.FilesEnabled = !c.pair.NoFiles
	if s.State == "idle" && s.Error == "" {
		s.Error = c.discoveryErr
	}
	if s.Role == "join" {
		s.Code = ""
	}
	if s.Devices == nil {
		s.Devices = []device{}
	}
	c.mu.Unlock()
	s.Addresses = localIPv4()
	return s
}

// The authenticated local settings page renews this short lease. An unpaired
// background process never advertises indefinitely after the user closes it.
func (c *controller) visit() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastVisit = time.Now()
	if c.current != nil || c.st.State != "idle" {
		return
	}
	c.beginLocked("host", "")
	a := c.current
	ctx, stop := context.WithCancel(a.ctx)
	a.discoveryStop = stop
	go discover(ctx, c.st.Name, func(devices []device, err error) {
		c.update(a, func(s *status) {
			if s.State != "idle" {
				return
			}
			s.Devices = devices
			c.discoveryErr = ""
			if err != nil {
				c.discoveryErr = "无法自动发现设备，可尝试手动输入局域网地址。"
			}
		})
	})
	go c.expireDiscovery(a, ctx)
}

func (c *controller) expireDiscovery(a *attempt, ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.mu.Lock()
			if c.current == a && c.st.State == "idle" && time.Since(c.lastVisit) > 25*time.Second {
				c.resetLocked("")
			}
			c.mu.Unlock()
		}
	}
}

func (c *controller) beginLocked(role, address string) {
	c.pair = pairing{Role: role, Address: address, Seed: make([]byte, ed25519.SeedSize)}
	rand.Read(c.pair.Seed)
	c.st.Role = role
	c.st.Address = address
	c.st.Devices = nil
	c.discoveryErr = ""
	c.startLocked()
}

func (c *controller) stopLocked() {
	if c.current != nil {
		c.recall = nil
		c.current.cancel()
		c.current = nil
	}
}
func (c *controller) resetLocked(message string) {
	c.stopLocked()
	c.st = status{Name: c.st.Name, State: "idle", Error: message}
	c.pair = pairing{}
}
func (c *controller) startLocked() {
	c.stopLocked()
	ctx, cancel := context.WithCancel(context.Background())
	a := &attempt{ctx: ctx, cancel: cancel, approved: make(chan string, 1)}
	c.current = a
	if c.st.Paired || c.st.Role == "join" {
		c.st.Error = ""
	}
	if c.st.Paired {
		c.st.State = "reconnecting"
	} else if c.st.Role == "host" {
		c.st.State = "idle"
	} else {
		c.st.State = "connecting"
	}
	go c.run(a, c.pair, c.st.Name)
}
func (c *controller) control(cmd command) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch cmd.Action {
	case "join":
		if c.st.State != "idle" {
			break
		}
		address := strings.TrimSpace(cmd.Address)
		if !privateIP(address) {
			return errors.New("请输入对方的局域网 IPv4 地址。")
		}
		for _, s := range localIPv4() {
			if address == s {
				return errors.New("这是本机地址，请选择另一台设备。")
			}
		}
		c.beginLocked("join", address)
		return nil
	case "approve":
		if c.st.State != "confirm" {
			break
		}
		code := strings.ReplaceAll(cmd.Code, " ", "")
		if len(code) != 8 || strings.Trim(code, "0123456789") != "" {
			return errors.New("请输入 8 位数字配对码。")
		}
		if c.st.Role == "host" && (!c.st.Entered || cmd.Code != c.st.Code) {
			return errors.New("请先在另一台设备输入当前配对码。")
		}
		c.st.State = "waiting"
		c.st.Error = ""
		c.current.approved <- code
		return nil
	case "cancel":
		if c.st.Paired {
			break
		}
		c.resetLocked("")
		return nil
	case "files-on", "files-off":
		if !c.st.Paired {
			break
		}
		p := c.pair
		p.NoFiles = cmd.Action == "files-off"
		if p.NoFiles == c.pair.NoFiles {
			return nil
		}
		if err := c.saveLocked(p); err != nil {
			return err
		}
		c.st.Last = ""
		// Re-negotiate with a new revision baseline, even if a transfer is active.
		if !p.Paused {
			c.startLocked()
		}
		return nil
	case "pause", "resume":
		if !c.st.Paired {
			break
		}
		p := c.pair
		p.Paused = cmd.Action == "pause"
		if p.Paused == c.pair.Paused {
			return nil
		}
		if err := c.saveLocked(p); err != nil {
			return err
		}
		if p.Paused {
			c.stopLocked()
			c.st.State = "paused"
			c.st.Error = ""
		} else {
			c.startLocked()
		}
		return nil
	case "forget":
		if !c.st.Paired {
			break
		}
		if err := os.Remove(c.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("无法删除配对信息，请检查目录权限。")
		}
		c.resetLocked("")
		return nil
	}
	return errors.New("连接状态已变化，请重试。")
}

func (c *controller) update(a *attempt, fn func(*status)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current != a || a.ctx.Err() != nil {
		return false
	}
	fn(&c.st)
	return true
}
func (c *controller) report(a *attempt, message string) {
	c.update(a, func(s *status) { s.Last = fmt.Sprintf("%s · %s", time.Now().Format("15:04:05"), message) })
}

const defaultPort = 47321
