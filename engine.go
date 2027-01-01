package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Engine struct {
	mu      sync.Mutex
	dir     string
	run     *engineRun
	infoMu  sync.Mutex
	state   string
	message string
	hw      Hardware
	hwOnce  sync.Once
}

type engineRun struct {
	key, url, apiKey string
	cmd              *exec.Cmd
	done             chan struct{}
}

func (r *engineRun) alive() bool {
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

func (e *Engine) setState(s, m string) {
	e.infoMu.Lock()
	e.state, e.message = s, m
	e.infoMu.Unlock()
}

func (e *Engine) info() (string, string) {
	e.infoMu.Lock()
	defer e.infoMu.Unlock()
	return e.state, e.message
}

func (e *Engine) stop() {
	if e.run != nil {
		e.run.cmd.Process.Kill()
		<-e.run.done
		e.run = nil
	}
}

func (e *Engine) shutdown() { e.mu.Lock(); defer e.mu.Unlock(); e.stop(); e.setState("idle", "") }

func (e *Engine) ready(ctx context.Context, path string, s Settings) (*engineRun, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	gpu := "auto"
	if s.GPULayers != nil {
		gpu = strconv.Itoa(*s.GPULayers)
	}
	key := fmt.Sprintf("%s|%d|%s", path, *s.Context, gpu)
	if e.run != nil && e.run.key == key && e.run.alive() {
		return e.run, nil
	}
	e.stop()
	if err := checkGGUF(path); err != nil {
		e.setState("error", err.Error())
		return nil, err
	}
	e.setState("loading", "Loading the model…")
	exe, err := engineExe(e.dir)
	if err != nil {
		err = fmt.Errorf("the model engine could not be unpacked: %w", err)
		e.setState("error", err.Error())
		return nil, err
	}
	r, err := e.start(ctx, exe, path, *s.Context, gpu)
	if err != nil && ctx.Err() == nil && gpu != "0" {
		e.setState("loading", "The graphics card could not load the model. Trying the processor…")
		var err2 error
		if r, err2 = e.start(ctx, exe, path, *s.Context, "0"); err2 == nil {
			err = nil
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			e.setState("idle", "")
			return nil, ctx.Err()
		}
		e.setState("error", err.Error())
		return nil, err
	}
	r.key = key
	e.run = r
	e.setState("ready", "")
	return r, nil
}

func (e *Engine) start(ctx context.Context, exe, path string, ctxLen int, gpu string) (*engineRun, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	b := make([]byte, 16)
	rand.Read(b)
	r := &engineRun{url: "http://127.0.0.1:" + strconv.Itoa(port), apiKey: hex.EncodeToString(b), done: make(chan struct{})}
	args := []string{"-m", path, "-c", strconv.Itoa(ctxLen), "-np", "1", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--cache-ram", "1024", "--cors-origins", "localhost", "-ngl", gpu}
	if gpu == "0" {
		args = append(args, "--device", "none")
	}
	r.cmd = engineCommand(context.Background(), exe, args...)
	r.cmd.Env = append(os.Environ(), "LLAMA_API_KEY="+r.apiKey)
	logPath := filepath.Join(e.dir, "engine-log.txt")
	lf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	r.cmd.Stdout, r.cmd.Stderr = lf, lf
	if err := r.cmd.Start(); err != nil {
		return nil, fmt.Errorf("the model engine did not start: %w", err)
	}
	dieWithParent(r.cmd)
	go func() { r.cmd.Wait(); close(r.done) }()
	hc := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	for {
		select {
		case <-r.done:
			return nil, errors.New("the model could not be loaded. " + whyFailed(logPath))
		case <-ctx.Done():
			r.cmd.Process.Kill()
			<-r.done
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		if res, err := hc.Get(r.url + "/health"); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return r, nil
			}
		}
	}
}

func engineCommand(ctx context.Context, exe string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, exe, args...)
	c.Dir = filepath.Dir(exe)
	hide(c)
	return c
}

func whyFailed(p string) string {
	b, _ := os.ReadFile(p)
	best := ""
	for _, l := range strings.Split(string(b), "\n") {
		if _, why, ok := strings.Cut(l, "error loading model: "); ok {
			best = strings.TrimSpace(why)
		} else if best == "" && strings.Contains(strings.ToLower(l), "out of memory") {
			best = strings.TrimSpace(l)
		}
	}
	if best == "" {
		return "Details are in " + p
	}
	if strings.Contains(best, "failed to load model from") {
		return "The file may be damaged or not fully downloaded."
	}
	return clip(best, 300)
}

func checkGGUF(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return errors.New("the model file cannot be opened: " + p)
	}
	defer f.Close()
	m := make([]byte, 4)
	io.ReadFull(f, m)
	if string(m) != "GGUF" {
		return errors.New("this file is not a valid GGUF model. It may be damaged or not fully downloaded.")
	}
	return nil
}

var engineHTTP = &http.Client{Transport: &http.Transport{Proxy: nil}}

func (a *App) engineChat(ctx context.Context, s Settings, path string, msgs, defs []obj, h handlers) (cut bool, err error) {
	r, err := a.engine.ready(ctx, path, s)
	if err != nil {
		return false, err
	}
	req := obj{"messages": msgs, "stream": true, "timings_per_token": true}
	if defs != nil {
		req["tools"] = defs
	}
	if s.Think != "auto" {
		req["chat_template_kwargs"] = obj{"enable_thinking": s.Think == "on"}
	}
	set := func(k string, ok bool, v any) {
		if ok {
			req[k] = v
		}
	}
	set("temperature", s.Temperature != nil, s.Temperature)
	set("top_p", s.TopP != nil, s.TopP)
	set("top_k", s.TopK != nil, s.TopK)
	set("repeat_penalty", s.RepeatPenalty != nil, s.RepeatPenalty)
	set("presence_penalty", s.PresencePenalty != nil, s.PresencePenalty)
	set("max_tokens", s.MaxTokens != nil, s.MaxTokens)
	body, err := json.Marshal(req)
	if err != nil {
		return false, err
	}
	hr, err := http.NewRequestWithContext(ctx, "POST", r.url+"/v1/chat/completions", strings.NewReader(string(body)))
	if err != nil {
		return false, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+r.apiKey)
	res, err := engineHTTP.Do(hr)
	if err != nil {
		return false, e2(ctx, r, err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
		return false, &requestError{engineError(b, res.Status)}
	}
	type delta struct {
		Content   string `json:"content"`
		Reasoning string `json:"reasoning_content"`
		ToolCalls []struct {
			Index    int
			Function struct{ Name, Arguments string }
		} `json:"tool_calls"`
	}
	type call struct{ name, args string }
	var calls []call
	br := bufio.NewReaderSize(res.Body, 64<<10)
	for {
		line, rerr := br.ReadString('\n')
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "error:") {
			return false, &requestError{engineError([]byte(strings.TrimPrefix(line, "error:")), "an error")}
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				break
			}
			var k struct {
				Choices []struct {
					Delta  delta
					Finish string `json:"finish_reason"`
				}
				Timings struct {
					Cache     int `json:"cache_n"`
					Prompt    int `json:"prompt_n"`
					Predicted int `json:"predicted_n"`
				}
				Error json.RawMessage
			}
			if err := json.Unmarshal([]byte(data), &k); err != nil {
				return false, err
			}
			if len(k.Error) > 0 {
				return false, &requestError{engineError([]byte(data), "an error")}
			}
			if t := k.Timings; t.Prompt+t.Cache > 0 {
				h.used(t.Cache + t.Prompt + t.Predicted)
			}
			for _, c := range k.Choices {
				if c.Delta.Reasoning != "" {
					h.think(c.Delta.Reasoning)
				}
				if c.Delta.Content != "" {
					h.text(c.Delta.Content)
				}
				for _, t := range c.Delta.ToolCalls {
					if t.Index < 0 || t.Index > 63 {
						continue
					}
					for len(calls) <= t.Index {
						calls = append(calls, call{})
					}
					calls[t.Index].name += t.Function.Name
					calls[t.Index].args += t.Function.Arguments
				}
				if c.Finish == "length" {
					cut = true
				}
			}
		}
		if rerr != nil {
			return false, e2(ctx, r, errors.New("the model stopped in the middle of the answer"))
		}
	}
	for _, c := range calls {
		args := map[string]any{}
		json.Unmarshal([]byte(c.args), &args)
		h.tool(ToolCall{Name: c.name, Args: args})
	}
	return cut, nil
}

func e2(ctx context.Context, r *engineRun, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-r.done:
		return errors.New("the model engine stopped unexpectedly, possibly because the computer ran out of memory. Send the message again, or lower the context length in Settings.")
	case <-time.After(500 * time.Millisecond):
		return err
	}
}

type requestError struct{ msg string }

func (e *requestError) Error() string { return e.msg }

func (e *requestError) tooLong() bool {
	return strings.Contains(e.msg, "context size") || strings.Contains(e.msg, "exceed_context")
}

func engineError(b []byte, fallback string) string {
	var v struct {
		Error struct{ Message, Type string }
	}
	if json.Unmarshal(b, &v) == nil && v.Error.Message != "" {
		return v.Error.Message + map[bool]string{true: " (exceed_context)", false: ""}[strings.Contains(v.Error.Type, "exceed_context")]
	}
	var m struct{ Message string }
	if json.Unmarshal(b, &m) == nil && m.Message != "" {
		return m.Message
	}
	return "the model engine answered " + fallback
}
