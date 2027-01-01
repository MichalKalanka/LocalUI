package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Settings struct {
	OllamaURL    string            `json:"ollamaUrl"`
	Model        string            `json:"model"`
	Files        []string          `json:"files"`
	SystemPrompt string            `json:"systemPrompt"`
	Think        string            `json:"think"`
	Web          bool              `json:"web"`
	OpenBrowser  bool              `json:"openBrowser"`
	PerModel     map[string]Params `json:"perModel"`
	Workspaces   []Workspace       `json:"workspaces"`
	Params       `json:"-"`
}

func defaults() Settings {
	return Settings{OllamaURL: "http://127.0.0.1:11434", Think: "auto", Web: true, OpenBrowser: true,
		SystemPrompt: "You are a helpful assistant. Answer in the language the user writes in."}
}

func (s *Settings) check() error {
	s.OllamaURL = strings.TrimRight(strings.TrimSpace(s.OllamaURL), "/")
	if s.OllamaURL == "" {
		s.OllamaURL = defaults().OllamaURL
	}
	if !strings.HasPrefix(s.OllamaURL, "http://") && !strings.HasPrefix(s.OllamaURL, "https://") {
		return errors.New("the Ollama address must start with http://")
	}
	if s.Think != "on" && s.Think != "off" {
		s.Think = "auto"
	}
	return nil
}

type ToolCall struct {
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
	Result string         `json:"result"`
	Failed bool           `json:"failed,omitempty"`
	Undo   string         `json:"undo,omitempty"`
}

type Message struct {
	Role     string     `json:"role"`
	Content  string     `json:"content"`
	Thinking string     `json:"thinking,omitempty"`
	Tools    []ToolCall `json:"tools,omitempty"`
}

type Chat struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Updated  time.Time `json:"updated"`
	Space    string    `json:"workspace,omitempty"`
	Used     int       `json:"used,omitempty"`
	Messages []Message `json:"messages,omitempty"`
}

type Store struct {
	mu  sync.Mutex
	dir string
	set Settings
}

func NewStore(dir string) *Store {
	s := &Store{dir: dir, set: defaults()}
	os.MkdirAll(filepath.Join(dir, "chats"), 0o700)
	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		v := defaults()
		if json.Unmarshal(b, &v) == nil && v.check() == nil {
			s.set = v
		}
	}
	return s
}

func (s *Store) Settings() Settings { s.mu.Lock(); defer s.mu.Unlock(); return s.set }

func (s *Store) SaveSettings(v Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set = v
	return writeFile(filepath.Join(s.dir, "settings.json"), v)
}

func (s *Store) Update(fn func(*Settings)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.set)
	return writeFile(filepath.Join(s.dir, "settings.json"), s.set)
}

func writeFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

var idRE = regexp.MustCompile(`^[0-9a-z-]{1,40}$`)

func (s *Store) path(id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", errors.New("bad chat id")
	}
	return filepath.Join(s.dir, "chats", id+".json"), nil
}

func (s *Store) Load(id string) (*Chat, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	c := &Chat{}
	return c, json.Unmarshal(b, c)
}

func (s *Store) Save(c *Chat) error {
	p, err := s.path(c.ID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFile(p, c)
}

func (s *Store) Delete(id string) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.Remove(p)
}

func (s *Store) List() []Chat {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Chat{}
	files, _ := filepath.Glob(filepath.Join(s.dir, "chats", "*.json"))
	for _, f := range files {
		var c Chat
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &c) == nil {
			c.Messages = nil
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}
