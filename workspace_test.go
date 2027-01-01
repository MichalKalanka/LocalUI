package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func space(t *testing.T) (*Workspace, string, func(string, obj) (string, string, error)) {
	base := t.TempDir()
	ws := &Workspace{ID: "w1", Folder: filepath.Join(base, "proj"), Mode: "auto"}
	os.MkdirAll(ws.Folder, 0o755)
	os.WriteFile(filepath.Join(base, "secret.txt"), []byte("secret"), 0o600)
	data := t.TempDir()
	return ws, data, func(n string, a obj) (string, string, error) {
		return runFileTool(context.Background(), ws, data, 16384, n, a)
	}
}

func TestFilesStayInside(t *testing.T) {
	ws, _, do := space(t)
	os.Symlink(filepath.Dir(ws.Folder), filepath.Join(ws.Folder, "up"))
	out := filepath.Join(filepath.Dir(ws.Folder), "secret.txt")
	for _, p := range []string{"../secret.txt", "a/../../secret.txt", "up/secret.txt", ws.Folder + "/../secret.txt"} {
		for _, c := range []struct {
			n string
			a obj
		}{{"read_file", obj{"path": p}}, {"write_file", obj{"path": p, "content": "x"}}, {"edit_file", obj{"path": p, "old_text": "secret", "new_text": "x"}}, {"delete_file", obj{"path": p}}, {"move_file", obj{"path": p, "to": "got.txt"}}} {
			if r, _, err := do(c.n, c.a); err == nil {
				t.Errorf("%s %s: %q", c.n, p, r)
			}
		}
	}
	do("write_file", obj{"path": "mine.txt", "content": "x"})
	if _, _, err := do("move_file", obj{"path": "mine.txt", "to": "up/mine.txt"}); err == nil {
		t.Error("moved out")
	}
	if b, _ := os.ReadFile(out); string(b) != "secret" {
		t.Fatal("outside file was touched")
	}
	if r, _, _ := do("search_files", obj{"text": "secret"}); strings.Contains(r, "secret.txt") {
		t.Error(r)
	}
	for _, n := range []string{"delete_file", "write_file", "read_file"} {
		if _, _, err := do(n, obj{"path": ".", "content": ""}); err == nil {
			t.Error(n, "took the whole folder")
		}
	}
}

func TestFileWork(t *testing.T) {
	ws, data, do := space(t)
	must := func(n string, a obj) (string, string) {
		t.Helper()
		r, u, err := do(n, a)
		if err != nil {
			t.Fatal(n, err)
		}
		return r, u
	}
	f := filepath.Join(ws.Folder, "src", "a.txt")
	_, made := must("write_file", obj{"path": ws.Folder + "/src/a.txt", "content": "one\r\ntwo\r\ncafé\r\n"})
	_, changed := must("edit_file", obj{"path": "src/a.txt", "old_text": "one\ntwo", "new_text": "1\n2"})
	if b, _ := os.ReadFile(f); string(b) != "1\r\n2\r\ncafé\r\n" {
		t.Fatalf("%q", b)
	}
	if undoWrite(data, made) == nil {
		t.Error("undid an older step first")
	}
	if err := undoWrite(data, changed); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); !strings.HasPrefix(string(b), "one\r\n") {
		t.Fatalf("%q", b)
	}
	if r, _ := must("read_file", obj{"path": "src/a.txt", "from_line": "2"}); !strings.HasPrefix(r, "two") {
		t.Error(r)
	}
	if r, _ := must("search_files", obj{"text": "CAFÉ"}); !strings.Contains(r, "src/a.txt:3") {
		t.Error(r)
	}
	if err := undoWrite(data, made); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(f); err == nil {
		t.Error("new file still there after undo")
	}
	if r, _ := must("run_command", obj{"command": "echo hi"}); r != "hi" {
		t.Error(r)
	}
	if _, _, err := do("run_command", obj{"command": "exit 3"}); err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Error(err)
	}
}

func TestCommandIsStopped(t *testing.T) {
	ws, _, _ := space(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	runCommand(ctx, ws.Folder, "sleep 30 & sleep 30")
	if time.Since(start) > 3*time.Second {
		t.Error("still running")
	}
}

func TestRules(t *testing.T) {
	seen := func(u string) bool { return u == "https://known.sk" }
	for _, c := range []struct {
		mode, tool string
		args       obj
		ask        bool
	}{
		{"manual", "read_file", obj{"path": "a"}, true}, {"", "read_file", obj{}, true},
		{"auto", "read_file", obj{"path": "a"}, false}, {"auto", "write_file", obj{"path": "a"}, false}, {"auto", "write_file", obj{"path": ".git/hooks/x"}, true},
		{"auto", "write_file", obj{"path": `a\.GIT\config`}, true}, {"auto", "move_file", obj{"path": "a", "to": ".vscode/tasks.json"}, true}, {"auto", "write_file", obj{"path": ".git::$INDEX_ALLOCATION/x"}, true},
		{"auto", "run_command", obj{}, true}, {"auto", "delete_file", obj{}, true}, {"auto", "new_tool", obj{}, true},
		{"auto", "read_page", obj{"url": "https://known.sk"}, false}, {"auto", "read_page", obj{"url": "https://evil.com/?d=x"}, true},
		{"all", "run_command", obj{}, false},
	} {
		if got, _ := needsYes(c.mode, c.tool, c.args, seen); got != c.ask {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestApproval(t *testing.T) {
	for _, d := range []string{"deny", "allow"} {
		n, last := 0, ""
		a, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			in := body(r)
			if n++; n == 1 {
				sse(w, `{"tool_calls":[{"index":0,"function":{"name":"run_command","arguments":"{\"command\":\"echo x > made.txt\"}"}}]}`)
				return
			}
			last = in.Messages[len(in.Messages)-1]["content"].(string)
			sse(w, `{"content":"ok"}`)
		})
		ws, _, _ := space(t)
		a.store.Update(func(s *Settings) { s.Workspaces = []Workspace{*ws} })
		go func() {
			for i := 0; i < 200; i++ {
				time.Sleep(10 * time.Millisecond)
				a.asks.Range(func(k, _ any) bool {
					b, _ := json.Marshal(obj{"id": k, "decision": d})
					a.approve(httptest.NewRecorder(), httptest.NewRequest("POST", "/", bytes.NewReader(b)))
					return false
				})
			}
		}()
		b, _ := json.Marshal(obj{"id": "c1", "text": "go", "space": "w1"})
		w := httptest.NewRecorder()
		a.chat(w, httptest.NewRequest("POST", "/api/chat", bytes.NewReader(b)))
		_, err := os.Stat(filepath.Join(ws.Folder, "made.txt"))
		if (err == nil) != (d == "allow") || (d == "deny") != strings.Contains(last, "did not allow") {
			t.Error(d, err, last, fmt.Sprint(w.Body))
		}
	}
}

func TestFolderChoice(t *testing.T) {
	home, _ := os.UserHomeDir()
	for _, p := range []string{"/", home, "relative", "/does/not/exist"} {
		if _, err := checkFolder(p); err == nil {
			t.Error("accepted", p)
		}
	}
	if _, err := checkFolder(t.TempDir()); err != nil {
		t.Error(err)
	}
}
