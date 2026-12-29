package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed web
var assets embed.FS

func handler(c *controller, host, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src blob:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		origin := r.Header.Get("Origin")
		if r.Host != host || (origin != "" && origin != "http://"+host) {
			http.Error(w, "Forbidden", 403)
			return
		}
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			reply := json.NewEncoder(w)
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
				w.WriteHeader(401)
				reply.Encode(map[string]string{"error": "请从 SnipLink 菜单重新打开此页面。"})
				return
			}
			switch {
			case path == "/api/history" || strings.HasPrefix(path, "/api/history/item/"):
				c.historyHTTP(w, r)
				return
			case path == "/api/control" && r.Method == http.MethodPost:
				var cmd command
				raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
				if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(raw, &cmd) != nil {
					w.WriteHeader(400)
					reply.Encode(map[string]string{"error": "请求格式错误"})
					return
				}
				if err = c.control(cmd); err != nil {
					w.WriteHeader(400)
					reply.Encode(map[string]string{"error": err.Error()})
					return
				}
			case path == "/api/state" && r.Method == http.MethodGet:
				c.visit()
			default:
				w.WriteHeader(405)
				return
			}
			reply.Encode(c.snapshot())
			return
		}
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		switch path {
		case "/", "/history":
			path = "/index.html"
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "/app.css", "/history.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "/app.js", "/history.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/favicon.ico":
			w.WriteHeader(204)
			return
		default:
			http.NotFound(w, r)
			return
		}
		b, _ := assets.ReadFile("web" + path)
		w.Write(b)
	})
}

type endpoint struct {
	Port   int
	Token  string
	Parent int
}

func (e endpoint) url(history bool) string {
	page := ""
	if history {
		page = "history"
	}
	return fmt.Sprintf("http://127.0.0.1:%d/%s#%s", e.Port, page, e.Token)
}

func runApp(parent int, show, history bool) error {
	if parent <= 1 {
		return errors.New("start from the SnipLink menu")
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "SnipLink")
	if !show && !newHistory(dir).optedIn() {
		if _, err = os.Stat(filepath.Join(dir, "pairing.dat")); os.IsNotExist(err) {
			return nil
		}
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "session.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	stateFile := filepath.Join(dir, "local-session.json")
	for i := 0; !lockExclusive(lock); i++ {
		if i > 65 {
			return errors.New("previous process did not exit")
		}
		b, _ := os.ReadFile(stateFile)
		var e endpoint
		if json.Unmarshal(b, &e) == nil && e.Parent == parent && e.Port > 0 && e.Port <= 65535 && len(e.Token) == 43 {
			if show {
				return openBrowser(e.url(history))
			}
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer ln.Close()
	secret := make([]byte, 32)
	rand.Read(secret)
	ep := endpoint{ln.Addr().(*net.TCPAddr).Port, base64.RawURLEncoding.EncodeToString(secret), parent}
	data, _ := json.Marshal(ep)
	if err = atomicWrite(stateFile, data); err != nil {
		return err
	}
	defer func() {
		if b, _ := os.ReadFile(stateFile); bytes.Equal(b, data) {
			os.Remove(stateFile)
		}
	}()
	hostname, _ := os.Hostname()
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	fileRoot := filepath.Join(cache, "SnipLink", "ReceivedFiles")
	cleanInterrupted(fileRoot)
	pruneFiles(fileRoot, "", time.Now())
	c := controllerWithCache(dir, fileRoot, hostname, defaultPort, openClipboard)
	defer func() { c.hist.mu.Lock(); c.hist.stop(); c.hist.mu.Unlock() }()
	srv := &http.Server{Handler: handler(c, ln.Addr().String(), ep.Token), ReadTimeout: 5 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	defer srv.Close()
	if show {
		if err = openBrowser(ep.url(history)); err != nil {
			return err
		}
	}
	parentExit := parentDone(parent)
	sweep := time.NewTicker(time.Hour)
	defer sweep.Stop()
	for {
		select {
		case now := <-sweep.C:
			pruneFiles(fileRoot, "", now)
		case <-parentExit:
			c.mu.Lock()
			c.stopLocked()
			c.mu.Unlock()
			return nil
		case err := <-stopped:
			return err
		}
	}
}

func main() {
	show := flag.Bool("open", false, "show local settings")
	history := flag.Bool("history", false, "show local clipboard history")
	parent := flag.Int("parent", 0, "SnipLink process ID")
	flag.Parse()
	if err := runApp(*parent, *show || *history, *history); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
