package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func body(r *http.Request) (o struct {
	Messages []obj
	Tools    []obj
}) {
	json.NewDecoder(r.Body).Decode(&o)
	return
}

func setup(t *testing.T, engine http.HandlerFunc) (*App, string) {
	t.Helper()
	allowPrivate = true
	t.Cleanup(func() { allowPrivate = false })
	t.Setenv("HTTPS_PROXY", "")
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<title>Facts</title><script>bad()</script><nav>menu</nav><p>"+strings.Repeat("The tower is 42 metres tall. ", 30)+"</p>")
	}))
	t.Cleanup(site.Close)
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	model := filepath.Join(dir, "m.gguf")
	os.WriteFile(model, []byte("GGUF"), 0o600)
	a := &App{store: NewStore(dir), engine: &Engine{dir: dir}}
	a.engine.hwOnce.Do(func() {})
	a.store.Update(func(s *Settings) { s.Model = "file:" + model })
	s := a.effective(context.Background(), a.store.Settings())
	a.engine.run = &engineRun{key: fmt.Sprintf("%s|%d|auto", model, *s.Context), url: srv.URL, done: make(chan struct{})}
	return a, site.URL
}

func ask(t *testing.T, a *App, text string) (events []obj) {
	t.Helper()
	b, _ := json.Marshal(obj{"id": "c1", "text": text})
	w := httptest.NewRecorder()
	a.chat(w, httptest.NewRequest("POST", "/api/chat", bytes.NewReader(b)))
	for _, l := range strings.Split(strings.TrimSpace(w.Body.String()), "\n") {
		var e obj
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad event %q", l)
		}
		if e["type"] == "error" {
			t.Fatalf("error event: %v", e["text"])
		}
		events = append(events, e)
	}
	return
}

func sse(w io.Writer, deltas ...string) {
	for _, d := range deltas {
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\n", d)
	}
	io.WriteString(w, "data: [DONE]\n\n")
}

func TestToolLoop(t *testing.T) {
	var url string
	n := 0
	a, u := setup(t, func(w http.ResponseWriter, r *http.Request) {
		in := body(r)
		n++
		if n == 1 {
			if len(in.Tools) != 3 {
				t.Errorf("tools = %d", len(in.Tools))
			}
			arg, _ := json.Marshal(`"` + url + `"}`)
			sse(w, `{"reasoning_content":"look it up"}`, `{"tool_calls":[{"index":0,"function":{"name":"read_page","arguments":"{\"url\":"}}]}`,
				`{"tool_calls":[{"index":0,"function":{"arguments":`+string(arg)+`}}]}`)
			return
		}
		last := in.Messages[len(in.Messages)-1]
		if last["role"] != "tool" || !strings.Contains(last["content"].(string), "42 metres") || strings.Contains(last["content"].(string), "menu") {
			t.Errorf("tool result = %v", last)
		}
		if in.Messages[len(in.Messages)-2]["tool_calls"] == nil {
			t.Error("call missing from history")
		}
		sse(w, `{"content":"It is "}`, `{"content":"42 m."}`)
	})
	url = u
	ask(t, a, "How tall? See "+url)
	c, err := a.store.Load("c1")
	if err != nil || len(c.Messages) != 3 || c.Messages[2].Content != "It is 42 m." || c.Messages[1].Thinking != "look it up" {
		t.Fatalf("saved chat = %+v, %v", c, err)
	}
}

func TestPromptFallbackAndTooLong(t *testing.T) {
	var url string
	n := 0
	a, u := setup(t, func(w http.ResponseWriter, r *http.Request) {
		in := body(r)
		n++
		switch {
		case n == 1:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"too big","type":"exceed_context_size_error"}}`)
		case in.Tools != nil:
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"message":"template error","type":"server_error"}}`)
		case n == 3:
			sse(w, `{"content":"plan</think>ok <tool_"}`, `{"content":"call>\n<function=read_page>\n<parameter=url>\n`+url+`\n</parameter>\n</function>\n</tool_call>"}`)
		default:
			if s := in.Messages[len(in.Messages)-1]["content"].(string); !strings.Contains(s, "<tool_response>") {
				t.Errorf("last = %v", s)
			}
			sse(w, `{"content":"done"}`)
		}
	})
	url = u
	ask(t, a, "hi, see "+url)
	c, _ := a.store.Load("c1")
	if len(c.Messages) != 3 || c.Messages[1].Thinking != "plan" || c.Messages[1].Content != "ok" || c.Messages[2].Content != "done" {
		t.Fatalf("%+v", c.Messages)
	}
}

func TestStepLimit(t *testing.T) {
	a, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if body(r).Tools == nil {
			sse(w, `{"content":"enough"}`)
			return
		}
		sse(w, `{"tool_calls":[{"index":0,"function":{"name":"nope","arguments":"{}"}}]}`)
	})
	ask(t, a, "loop")
	c, _ := a.store.Load("c1")
	if len(c.Messages) != maxSteps+2 {
		t.Fatal(len(c.Messages))
	}
}

func TestHistoryFits(t *testing.T) {
	s := defaults()
	var ms []Message
	for i := 0; i < 20; i++ {
		ms = append(ms, Message{Role: "user", Content: strings.Repeat("q", 900)}, Message{Role: "assistant", Content: "a", Tools: []ToolCall{{Name: "read_page", Result: strings.Repeat("r", 9000)}}})
	}
	ms = append(ms, Message{Role: "user", Content: "current question"})
	b, _ := json.Marshal(history(ms, s, nil, nil, openAIStyle, 9000))
	if len(b) > 14000 || !bytes.Contains(b, []byte("current question")) {
		t.Fatal(len(b))
	}
}

func TestLocalNetworkIsBlocked(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	for _, u := range []string{"http://localhost:11434", "http://127.0.0.1", "http://192.168.1.1/admin", "http://[::1]/", "file:///c:/x", "javascript:alert(1)", "http://100.64.1.1"} {
		if _, err := webURL(u); err == nil {
			t.Error("allowed", u)
		}
	}
	for _, a := range []string{"127.0.0.1:80", "10.0.0.1:443", "[::ffff:127.0.0.1]:80", "169.254.169.254:80"} {
		if dialControl("", a, nil) == nil {
			t.Error("dialed", a)
		}
	}
	if u, err := webURL("example.com/a"); err != nil || u.String() != "https://example.com/a" {
		t.Error(u, err)
	}
}

func TestServerRejectsStrangers(t *testing.T) {
	a := &App{store: NewStore(t.TempDir()), engine: &Engine{}, token: "tok", addr: "127.0.0.1:1"}
	for _, c := range []struct {
		host, token string
		code        int
	}{{"127.0.0.1:1", "tok", 200}, {"127.0.0.1:1", "", 403}, {"evil.com", "tok", 403}} {
		r := httptest.NewRequest("GET", "/api/settings", nil)
		r.Host = c.host
		r.Header.Set("X-Token", c.token)
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, r)
		if w.Code != c.code {
			t.Error(c, w.Code)
		}
	}
}

func TestSearchParsers(t *testing.T) {
	for _, c := range []struct {
		page  string
		parse func(*html.Node) []hit
	}{
		{`<div class="result results_links"><h2><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&amp;rut=1">Go <b>dev</b></a></h2><a class="result__snippet">A language</a></div><div class="result result--ad"><a class="result__a" href="https://ad.com">ad</a></div>`, parseDDG},
		{`<ol><li class="b_algo"><h2><a href="https://www.bing.com/ck/a?!&amp;u=a1aHR0cHM6Ly9nby5kZXYv&amp;ntb=1">Go dev</a></h2><div class="b_caption"><p>A language</p></div></li></ol>`, parseBing},
		{`<ul class="results-standard"><li><h2><a class="title" href="https://go.dev/">Go dev</a></h2><p class="s">A language</p></li></ul>`, parseMojeek},
	} {
		d, _ := html.Parse(strings.NewReader(c.page))
		h := c.parse(d)
		if len(h) != 1 || h[0] != (hit{"Go dev", "https://go.dev/", "A language"}) {
			t.Errorf("%+v", h)
		}
	}
}

func TestScan(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "a", "node_modules"), 0o700)
	big := make([]byte, 2<<20)
	for _, f := range []string{"a/x.gguf", "a/mmproj-x.gguf", "a/y-00001-of-00002.gguf", "a/y-00002-of-00002.gguf", "a/node_modules/z.gguf"} {
		os.WriteFile(filepath.Join(d, f), big, 0o600)
	}
	if l := scan(context.Background(), map[string]int{d: 4}); len(l) != 2 {
		t.Errorf("%+v", l)
	}
}

func TestRelevant(t *testing.T) {
	if relevant("café London tomorrow", []hit{{title: "Pork recipes"}}) || !relevant("café London", []hit{{title: "Café guide"}}) {
		t.Error("relevance")
	}
}

func TestEmptyAnswerIsAskedAgain(t *testing.T) {
	n := 0
	a, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			sse(w, `{"reasoning_content":"hmm"}`)
			return
		}
		sse(w, `{"content":"here"}`)
	})
	ask(t, a, "x")
	if n != 2 {
		t.Fatal(n)
	}
}

func TestAutoValues(t *testing.T) {
	in := modelInfo(map[string]any{"general.architecture": "qwen35", "qwen35.context_length": 262144.0, "qwen35.block_count": 32.0,
		"qwen35.attention.head_count": 16.0, "qwen35.attention.head_count_kv": 4.0, "qwen35.embedding_length": 4096.0,
		"qwen35.attention.key_length": 256.0, "qwen35.attention.value_length": 256.0}, 5992326560)
	if in.KVPerTok != 32768 {
		t.Fatal(in.KVPerTok)
	}
	const gb = 1 << 30
	for _, c := range []struct {
		hw   Hardware
		want int
	}{{Hardware{GPUFree: 7 * gb}, 16384}, {Hardware{GPUFree: 11 * gb}, 65536}, {Hardware{GPUFree: 22 * gb}, 131072}, {Hardware{RAM: 32 * gb}, 16384}, {Hardware{RAM: 8 * gb}, 4096}} {
		if got := autoContext(in, c.hw); got != c.want {
			t.Errorf("%+v: %d", c.hw, got)
		}
	}
	p := Params{TopK: new(int)}.over(autoParams(in, Hardware{}, "auto"))
	if *p.Temperature != 1 || *p.TopK != 0 || *p.PresencePenalty != 1.5 {
		t.Error(p)
	}
}

func TestParseDevices(t *testing.T) {
	h := parseDevices("Available devices:\n  Vulkan0: Intel(R) UHD (8000 MiB, 900 MiB free)\n  Vulkan1: NVIDIA GeForce RTX 4070 (12282 MiB, 11000 MiB free)\n")
	if h.GPU != "NVIDIA GeForce RTX 4070" || h.GPUFree != 11000<<20 {
		t.Errorf("%+v", h)
	}
}

func TestReadGGUF(t *testing.T) {
	p := os.Getenv("OWNUI_GGUF")
	if p == "" {
		t.Skip("needs a model file")
	}
	m, err := readGGUF(p)
	in := modelInfo(m, 0)
	t.Logf("%+v %v", in, err)
	if err != nil || in.MaxCtx == 0 || in.Layers == 0 || in.KVPerTok == 0 {
		t.Fail()
	}
}

func TestListDevicesDoesNotWaitForExit(t *testing.T) {
	start := time.Now()
	h := parseDevices(listDevices(exec.Command("sh", "-c", `printf 'Available devices:\n  Vulkan0: Card (8000 MiB, 7000 MiB free)\n'; exec sleep 30`), 20*time.Second))
	if h.GPU != "Card" || time.Since(start) > 3*time.Second {
		t.Errorf("%+v after %s", h, time.Since(start))
	}
}
