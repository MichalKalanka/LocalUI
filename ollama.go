package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var ollamaHTTP = &http.Client{Transport: &http.Transport{Proxy: nil}}

func (a *App) call(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.store.Settings().OllamaURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := ollamaHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, errors.New(e.Error)
		}
		return nil, fmt.Errorf("Ollama answered %s", res.Status)
	}
	return res, nil
}

func (a *App) up(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := a.call(ctx, "GET", "/api/version", nil)
	if err != nil {
		return false
	}
	res.Body.Close()
	return true
}

func (a *App) ensureOllama(ctx context.Context) error {
	if a.up(ctx) {
		return nil
	}
	a.startMu.Lock()
	defer a.startMu.Unlock()
	if a.up(ctx) {
		return nil
	}
	if a.store.Settings().OllamaURL != defaults().OllamaURL {
		return errors.New("Cannot reach Ollama at the address in Settings.")
	}
	exe := findOllama()
	if exe == "" {
		return errors.New("Ollama is not installed on this computer.")
	}
	cmd := exec.Command(exe, "serve")
	hide(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("Ollama did not start: %w", err)
	}
	go cmd.Wait()
	for i := 0; i < 30; i++ {
		select {
		case <-ctx.Done():
			return errors.New("Ollama is still starting.")
		case <-time.After(500 * time.Millisecond):
		}
		if a.up(ctx) {
			return nil
		}
	}
	return errors.New("Ollama was started but does not answer.")
}

func findOllama() string {
	if p, err := exec.LookPath("ollama"); err == nil {
		return p
	}
	for _, base := range []string{os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles")} {
		if base == "" {
			continue
		}
		for _, p := range []string{filepath.Join(base, "Programs", "Ollama", "ollama.exe"), filepath.Join(base, "Ollama", "ollama.exe")} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func (a *App) ollamaModels(ctx context.Context) ([]string, error) {
	res, err := a.call(ctx, "GET", "/api/tags", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var t struct{ Models []struct{ Name string } }
	if err := json.NewDecoder(res.Body).Decode(&t); err != nil {
		return nil, err
	}
	out := []string{}
	for _, m := range t.Models {
		out = append(out, m.Name)
	}
	return out, nil
}

func (a *App) capabilities(ctx context.Context, model string) (tools, think bool, err error) {
	res, err := a.call(ctx, "POST", "/api/show", map[string]string{"model": model})
	if err != nil {
		return false, false, err
	}
	defer res.Body.Close()
	var s struct{ Capabilities []string }
	err = json.NewDecoder(res.Body).Decode(&s)
	return contains(s.Capabilities, "tools"), contains(s.Capabilities, "thinking"), err
}

type stream struct {
	w http.ResponseWriter
	f http.Flusher
}

func newStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "application/x-ndjson")
	f, _ := w.(http.Flusher)
	return &stream{w, f}
}

func (s *stream) send(v any) {
	b, _ := json.Marshal(v)
	s.w.Write(append(b, '\n'))
	s.f.Flush()
}

func (a *App) ollamaChat(ctx context.Context, s Settings, model string, msgs, defs []obj, canThink bool, h handlers) (cut bool, err error) {
	req := obj{"model": model, "messages": msgs, "stream": true, "options": options(s), "keep_alive": "15m"}
	if defs != nil {
		req["tools"] = defs
	}
	if canThink && s.Think != "auto" {
		req["think"] = s.Think == "on"
	}
	res, err := a.call(ctx, "POST", "/api/chat", req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	err = readChunks(res.Body, func(k chunk) {
		if k.Message.Thinking != "" {
			h.think(k.Message.Thinking)
		}
		h.text(k.Message.Content)
		for _, t := range k.Message.ToolCalls {
			h.tool(ToolCall{Name: t.Function.Name, Args: t.Function.Arguments})
		}
		if k.Done && k.Prompt > 0 {
			h.used(k.Prompt + k.Eval)
		}
		cut = k.DoneReason == "length"
	})
	return cut, err
}

type chunk struct {
	Message struct {
		Content   string
		Thinking  string
		ToolCalls []struct {
			Function struct {
				Name      string
				Arguments map[string]any
			}
		} `json:"tool_calls"`
	}
	Error      string
	Done       bool
	DoneReason string `json:"done_reason"`
	Prompt     int    `json:"prompt_eval_count"`
	Eval       int    `json:"eval_count"`
}

func readChunks(body io.Reader, fn func(chunk)) error {
	br := bufio.NewReaderSize(body, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var c chunk
			if e := json.Unmarshal(line, &c); e != nil {
				return e
			}
			if c.Error != "" {
				return errors.New(c.Error)
			}
			fn(c)
			if c.Done {
				return nil
			}
		}
		if err == io.EOF {
			return errors.New("Ollama stopped in the middle of the answer.")
		}
		if err != nil {
			return err
		}
	}
}
