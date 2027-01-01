package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserStaysOnTheWeb(t *testing.T) {
	if findBrowser() == "" {
		t.Skip("no browser")
	}
	t.Setenv("HTTPS_PROXY", "")
	var hits atomic.Int64
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		io.WriteString(w, "ROUTER-SECRET")
	}))
	defer router.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, router.URL, 302)
		case "/script":
			fmt.Fprintf(w, "<script>location.href=%q</script>", router.URL)
		case "/fetch":
			fmt.Fprintf(w, "<p id=x>start</p><script>fetch(%q).then(r=>r.text()).then(t=>x.textContent=t)</script>", router.URL)
		default:
			io.WriteString(w, "<p id=x></p><script>x.textContent='made by '+'script'</script>")
		}
	}))
	defer site.Close()
	allowHost = strings.TrimPrefix(site.URL, "http://")
	defer func() { allowHost = "" }()
	p, err := render(context.Background(), site.URL+"/")
	if err != nil || !strings.Contains(p.text(), "made by script") {
		t.Fatal("a normal page does not work:", err)
	}
	for _, path := range []string{"/redirect", "/script", "/fetch"} {
		if p, err := render(context.Background(), site.URL+path); err == nil && strings.Contains(p.text(), "SECRET") {
			t.Error(path, "reached the local network")
		}
	}
	if hits.Load() != 0 {
		t.Error("local requests:", hits.Load())
	}
}

func TestTunnel(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	addr, stop, err := guardProxy()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	echo, _ := net.Listen("tcp", "127.0.0.1:0")
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	connect := func(host string) string {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)
		b := make([]byte, 19+5)
		io.ReadFull(c, b[:19])
		if strings.Contains(string(b), "200 OK") {
			io.WriteString(c, "hello")
			io.ReadFull(c, b[19:])
		}
		return string(b)
	}
	for _, h := range []string{echo.Addr().String(), "localhost:443", "192.168.1.1:443", "[::1]:443", "router.local:443"} {
		if s := connect(h); !strings.Contains(s, " 403 ") {
			t.Errorf("%s: %q", h, s)
		}
	}
	allowHost = echo.Addr().String()
	defer func() { allowHost = "" }()
	if s := connect(allowHost); !strings.HasSuffix(s, "hello") {
		t.Errorf("tunnel: %q", s)
	}
}

func TestURLSeen(t *testing.T) {
	c := &Chat{Messages: []Message{
		{Role: "user", Content: "Look at example.com/a?b=1, (https://www.news.sk/x/) and https://en.wikipedia.org/wiki/Foo_(bar)."},
		{Role: "assistant", Content: "https://model.com/", Tools: []ToolCall{
			{Name: "web_search", Result: "Results from X for: q\n\n1. T\nhttps://found.sk/page\nsnippet https://snippet.sk"},
			{Name: "read_page", Result: "https://page.sk"}}},
	}}
	for u, want := range map[string]bool{
		"https://example.com/a?b=1": true, "https://example.com/a": true, "http://www.example.com/": true, "https://news.sk/x": true,
		"https://en.wikipedia.org/wiki/Foo_(bar)": true, "https://found.sk/page/": true,
		"https://example.com/a?b=12": false, "https://example.co": false, "https://example.com/a?b=1#chat": false, "https://x@example.com/a": false,
		"https://news.sk/secret": false, "https://found.sk/page?d=secret": false, "https://model.com": false, "https://page.sk": false, "https://snippet.sk": false, "": false,
	} {
		if urlSeen(c, u) != want {
			t.Error(u, !want)
		}
	}
}

func TestWebAsks(t *testing.T) {
	for _, d := range []string{"deny", "allow"} {
		n, last, u := 0, "", ""
		a, site := setup(t, func(w http.ResponseWriter, r *http.Request) {
			in := body(r)
			if n++; n == 1 {
				arg, _ := json.Marshal(`{"url":"` + u + `/?d=secret"}`)
				sse(w, `{"tool_calls":[{"index":0,"function":{"name":"read_page","arguments":`+string(arg)+`}}]}`)
				return
			}
			last = in.Messages[len(in.Messages)-1]["content"].(string)
			sse(w, `{"content":"ok"}`)
		})
		u = site
		asked := make(chan bool, 1)
		go func() {
			for i := 0; i < 300; i++ {
				time.Sleep(10 * time.Millisecond)
				a.asks.Range(func(k, _ any) bool {
					b, _ := json.Marshal(obj{"id": k, "decision": d})
					a.approve(httptest.NewRecorder(), httptest.NewRequest("POST", "/", bytes.NewReader(b)))
					asked <- true
					return false
				})
				if len(asked) > 0 {
					return
				}
			}
		}()
		ask(t, a, "go to "+site)
		if len(asked) != 1 || strings.Contains(last, "42 metres") != (d == "allow") {
			t.Error(d, len(asked), last)
		}
	}
}

func TestNoModelIsChosenByItself(t *testing.T) {
	a := &App{store: NewStore(t.TempDir()), engine: &Engine{dir: t.TempDir()}}
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeBig(t, home+"/new.gguf")
	a.store.Update(func(s *Settings) { s.OllamaURL = "http://127.0.0.1:1" })
	a.refresh()
	if l, _ := a.models.get(); len(l) != 1 || a.store.Settings().Model != "" {
		t.Error(l, a.store.Settings().Model)
	}
	id := "file:" + home + "/new.gguf"
	a.store.Update(func(s *Settings) { s.Model = id })
	a.engine.hwOnce.Do(func() {})
	a.refresh()
	if a.store.Settings().Model != id {
		t.Error("the user's choice was lost")
	}
}

func writeBig(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, append([]byte("GGUF"), make([]byte, 2<<20)...), 0o600); err != nil {
		t.Fatal(err)
	}
}
