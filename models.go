package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Model struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Size  int64  `json:"size"`
	mod   time.Time
}

type Models struct {
	mu       sync.Mutex
	list     []Model
	scanning bool
}

func (m *Models) get() ([]Model, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Model{}, m.list...), m.scanning
}

var partRE = regexp.MustCompile(`-(\d{5})-of-\d{5}\.gguf$`)

func isModelFile(name string, size int64) bool {
	n := strings.ToLower(name)
	if !strings.HasSuffix(n, ".gguf") || size < 1<<20 || strings.Contains(n, "mmproj") {
		return false
	}
	p := partRE.FindStringSubmatch(n)
	return p == nil || p[1] == "00001"
}

var skipDirs = map[string]bool{"node_modules": true, ".git": true, "appdata": true, "windows": true, "$recycle.bin": true, "system volume information": true, "program files": true, "program files (x86)": true, "programdata": true}

func scanRoots() map[string]int {
	r := map[string]int{}
	if h, err := os.UserHomeDir(); err == nil {
		r[h] = 1
		for _, d := range []string{"Downloads", "Desktop", "Documents", "OneDrive", "models", ".lmstudio", ".cache"} {
			r[filepath.Join(h, d)] = 6
		}
	}
	for _, d := range drives() {
		r[d] = 4
	}
	return r
}

func scan(ctx context.Context, roots map[string]int) []Model {
	seen := map[string]bool{}
	var out []Model
	for root, depth := range roots {
		base := strings.Count(filepath.Clean(root), string(filepath.Separator))
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if p != root && (skipDirs[strings.ToLower(d.Name())] || strings.Count(p, string(filepath.Separator))-base >= depth) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".gguf") {
				return nil
			}
			if m, ok := fileModel(p); ok && !seen[strings.ToLower(p)] {
				seen[strings.ToLower(p)] = true
				out = append(out, m)
			}
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mod.After(out[j].mod) })
	return out
}

func fileModel(p string) (Model, bool) {
	i, err := os.Stat(p)
	if err != nil || i.IsDir() || !isModelFile(filepath.Base(p), i.Size()) {
		return Model{}, false
	}
	return Model{ID: "file:" + p, Label: strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), Size: i.Size(), mod: i.ModTime()}, true
}

func (a *App) refresh() {
	a.models.mu.Lock()
	if a.models.scanning {
		a.models.mu.Unlock()
		return
	}
	a.models.scanning = true
	a.models.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	list := scan(ctx, scanRoots())
	for _, p := range a.store.Settings().Files {
		if m, ok := fileModel(p); ok && !has(list, m.ID) {
			list = append([]Model{m}, list...)
		}
	}
	if len(list) == 0 {
		a.ensureOllama(ctx)
	}
	if a.up(ctx) {
		names, _ := a.ollamaModels(ctx)
		for _, n := range names {
			list = append(list, Model{ID: "ollama:" + n, Label: n + " (Ollama)"})
		}
	}
	a.models.mu.Lock()
	for _, m := range a.models.list {
		if p, ok := strings.CutPrefix(m.ID, "file:"); ok && !has(list, m.ID) {
			if _, err := os.Stat(p); err == nil {
				list = append(list, m)
			}
		}
	}
	a.models.list, a.models.scanning = list, false
	a.models.mu.Unlock()

	a.store.Update(func(s *Settings) {
		if !has(list, s.Model) {
			s.Model = ""
			if len(list) > 0 {
				s.Model = list[0].ID
			}
		}
	})
	a.preload()
}

func has(l []Model, id string) bool {
	for _, m := range l {
		if m.ID == id {
			return true
		}
	}
	return false
}

func (a *App) preload() {
	s := a.store.Settings()
	if p, ok := strings.CutPrefix(s.Model, "file:"); ok {
		go func() { a.engine.ready(context.Background(), p, a.effective(context.Background(), s)) }()
	} else {
		go a.engine.shutdown()
	}
}
