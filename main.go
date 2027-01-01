package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui/index.html
var uiFS embed.FS

const (
	appVersion    = "1.2.1"
	preferredAddr = "127.0.0.1:47821"
)

type App struct {
	store   *Store
	engine  *Engine
	models  Models
	infos   sync.Map
	asks    sync.Map
	always  sync.Map
	token   string
	addr    string
	clients atomic.Int64
	seen    atomic.Bool
	last    atomic.Int64
	startMu sync.Mutex
	quit    chan struct{}
}

func main() {
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fatal("Own UI cannot create its data folder:\n" + err.Error())
		return
	}
	if f, err := os.Create(filepath.Join(dir, "log.txt")); err == nil {
		log.SetOutput(f)
	}
	noWindow := len(os.Args) > 1 && os.Args[1] == "--no-window"

	ln, err := net.Listen("tcp", preferredAddr)
	if err != nil {
		if alreadyRunning() {
			openWindow("http://"+preferredAddr+"/", dir)
			return
		}
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			fatal("Own UI cannot start its local server:\n" + err.Error())
			return
		}
	}
	b := make([]byte, 24)
	rand.Read(b)
	a := &App{store: NewStore(dir), engine: &Engine{dir: dir, state: "idle"}, token: hex.EncodeToString(b), addr: ln.Addr().String(), quit: make(chan struct{})}
	a.last.Store(time.Now().UnixNano())
	srv := &http.Server{Handler: a.routes(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	go a.refresh()
	go cleanUndo(dir)
	log.Printf("listening on %s", a.addr)

	if !noWindow {
		if err := openWindow("http://"+a.addr+"/", dir); err != nil {
			fatal("Own UI cannot open its window:\n" + err.Error())
			return
		}
		go a.exitWhenClosed()
	}
	<-a.quit
	srv.Close()
	a.engine.shutdown()
}

func (a *App) exitWhenClosed() {
	for range time.Tick(time.Second) {
		idle := time.Since(time.Unix(0, a.last.Load()))
		limit := 8 * time.Second
		if !a.seen.Load() {
			limit = 90 * time.Second
		}
		if a.clients.Load() == 0 && idle > limit {
			close(a.quit)
			return
		}
	}
}

func alreadyRunning() bool {
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	r, err := c.Get("http://" + preferredAddr + "/ping")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 64))
	return string(b) == "own-ui"
}

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "own-ui") })
	m.HandleFunc("GET /{$}", a.index)
	m.HandleFunc("GET /api/alive", a.alive)
	m.HandleFunc("GET /api/status", a.status)
	m.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.store.Settings()) })
	m.HandleFunc("PUT /api/settings", a.putSettings)
	m.HandleFunc("GET /api/params", a.getParams)
	m.HandleFunc("PUT /api/params", a.putParams)
	m.HandleFunc("GET /api/chats", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.store.List()) })
	m.HandleFunc("GET /api/chats/{id}", a.getChat)
	m.HandleFunc("PATCH /api/chats/{id}", a.renameChat)
	m.HandleFunc("DELETE /api/chats/{id}", a.deleteChat)
	m.HandleFunc("POST /api/workspaces", a.saveWorkspace)
	m.HandleFunc("DELETE /api/workspaces/{id}", a.dropWorkspace)
	m.HandleFunc("POST /api/pickfolder", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, obj{"path": pickFolder()}) })
	m.HandleFunc("POST /api/approve", a.approve)
	m.HandleFunc("POST /api/undo", a.undo)
	m.HandleFunc("POST /api/chat", a.chat)
	m.HandleFunc("POST /api/open", a.open)
	m.HandleFunc("POST /api/pick", a.pick)
	m.HandleFunc("POST /api/model", a.setModel)
	m.HandleFunc("POST /api/rescan", func(w http.ResponseWriter, r *http.Request) { go a.refresh(); writeJSON(w, obj{"ok": true}) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != a.addr {
			http.Error(w, "forbidden", 403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-Token") != a.token {
			http.Error(w, "forbidden", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		m.ServeHTTP(w, r)
	})
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	b, _ := uiFS.ReadFile("ui/index.html")
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'")
	io.WriteString(w, strings.Replace(string(b), "__TOKEN__", a.token, 1))
}

func (a *App) alive(w http.ResponseWriter, r *http.Request) {
	a.clients.Add(1)
	a.seen.Store(true)
	defer func() { a.last.Store(time.Now().UnixNano()); a.clients.Add(-1) }()
	f, _ := w.(http.Flusher)
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		if _, err := io.WriteString(w, "."); err != nil {
			return
		}
		f.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) status(w http.ResponseWriter, r *http.Request) {
	list, scanning := a.models.get()
	state, msg := a.engine.info()
	s := a.store.Settings()
	if !strings.HasPrefix(s.Model, "file:") {
		state, msg = "ready", ""
	}
	writeJSON(w, obj{"version": appVersion, "models": list, "scanning": scanning, "model": s.Model, "state": state, "message": msg})
}

func (a *App) setModel(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID, Path string }
	json.NewDecoder(r.Body).Decode(&in)
	if in.Path != "" {
		p := strings.Trim(strings.TrimSpace(in.Path), `"`)
		if !strings.EqualFold(filepath.Ext(p), ".gguf") || !filepath.IsAbs(p) {
			httpErr(w, 400, errors.New("Choose a file that ends with .gguf."))
			return
		}
		if err := checkGGUF(p); err != nil {
			httpErr(w, 400, err)
			return
		}
		in.ID = "file:" + p
		a.models.mu.Lock()
		if !has(a.models.list, in.ID) {
			i, _ := os.Stat(p)
			a.models.list = append([]Model{{ID: in.ID, Label: strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), Size: i.Size()}}, a.models.list...)
		}
		a.models.mu.Unlock()
	}
	if list, _ := a.models.get(); !has(list, in.ID) {
		httpErr(w, 400, errors.New("this model is no longer there"))
		return
	}
	err := a.store.Update(func(s *Settings) {
		s.Model = in.ID
		if p := strings.TrimPrefix(in.ID, "file:"); in.Path != "" && !contains(s.Files, p) {
			s.Files = append(s.Files, p)
		}
	})
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	a.preload()
	writeJSON(w, obj{"ok": true})
}

func (a *App) putSettings(w http.ResponseWriter, r *http.Request) {
	s := a.store.Settings()
	model, files, per, spaces := s.Model, s.Files, s.PerModel, s.Workspaces
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		httpErr(w, 400, err)
		return
	}
	s.Model, s.Files, s.PerModel, s.Workspaces = model, files, per, spaces
	if err := s.check(); err != nil {
		httpErr(w, 400, err)
		return
	}
	if err := a.store.SaveSettings(s); err != nil {
		httpErr(w, 500, err)
		return
	}
	a.preload()
	writeJSON(w, s)
}

func (a *App) getParams(w http.ResponseWriter, r *http.Request) {
	s := a.store.Settings()
	if s.Model == "" {
		httpErr(w, 400, errors.New("Choose a model first."))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	in, _ := a.info(ctx, s.Model)
	hw := a.engine.hardware()
	autos := obj{}
	for _, t := range []string{"auto", "on", "off"} {
		autos[t] = autoParams(in, hw, t)
	}
	writeJSON(w, obj{"model": s.Model, "params": s.PerModel[s.Model], "auto": autos, "info": in, "hardware": hw})
}

func (a *App) putParams(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model  string
		Params Params
	}
	err := json.NewDecoder(r.Body).Decode(&in)
	if err == nil {
		err = in.Params.check()
	}
	if err != nil {
		httpErr(w, 400, err)
		return
	}
	err = a.store.Update(func(s *Settings) {
		m := map[string]Params{in.Model: in.Params}
		for k, v := range s.PerModel {
			if k != in.Model {
				m[k] = v
			}
		}
		s.PerModel = m
	})
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	a.preload()
	writeJSON(w, obj{"ok": true})
}

func (a *App) getChat(w http.ResponseWriter, r *http.Request) {
	c, err := a.store.Load(r.PathValue("id"))
	if err != nil {
		httpErr(w, 404, errors.New("chat not found"))
		return
	}
	writeJSON(w, c)
}

func (a *App) renameChat(w http.ResponseWriter, r *http.Request) {
	var in struct{ Title string }
	json.NewDecoder(r.Body).Decode(&in)
	c, err := a.store.Load(r.PathValue("id"))
	if err != nil {
		httpErr(w, 404, errors.New("chat not found"))
		return
	}
	if t := strings.TrimSpace(in.Title); t != "" {
		c.Title = clip(t, 80)
	}
	if err := a.store.Save(c); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]string{"title": c.Title})
}

func (a *App) deleteChat(w http.ResponseWriter, r *http.Request) {
	if err := a.store.Delete(r.PathValue("id")); err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *App) open(w http.ResponseWriter, r *http.Request) {
	var in struct{ URL string }
	json.NewDecoder(r.Body).Decode(&in)
	u, err := webURL(in.URL)
	if err == nil {
		err = openExternal(u.String())
	}
	if err != nil {
		httpErr(w, 400, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *App) pick(w http.ResponseWriter, r *http.Request) {
	p, err := pickGGUF()
	if err != nil {
		httpErr(w, 500, err)
		return
	}
	writeJSON(w, map[string]string{"path": p})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
