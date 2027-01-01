//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func hide(*exec.Cmd) {}

func dataDir() string {
	if d := os.Getenv("OWNUI_DATA"); d != "" {
		return d
	}
	d, _ := os.UserConfigDir()
	return filepath.Join(d, "OwnUI")
}

func findBrowser() string {
	for _, n := range []string{"google-chrome", "chromium"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}
func extraBrowserArgs() []string { return []string{"--no-sandbox"} }
func openExternal(u string) error {
	fmt.Println("OPEN", u)
	return nil
}
func fatal(msg string)             { fmt.Fprintln(os.Stderr, msg) }
func pickGGUF() (string, error)    { return "", errors.New("not available here") }
func openWindow(u, _ string) error { fmt.Println("WINDOW", u); return nil }

func dieWithParent(*exec.Cmd)          {}
func totalRAM() int64                  { return 16 << 30 }
func drives() []string                 { return nil }
func engineExe(string) (string, error) { return os.Getenv("OWNUI_ENGINE"), nil }

const shellName = "sh"

func shell(cmd string) *exec.Cmd {
	c := exec.Command("sh", "-c", cmd)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c
}
func treeKiller(c *exec.Cmd) func() { return func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL) } }
func recycle(p string) error        { return os.RemoveAll(p) }
func pickFolder() string            { return "" }
