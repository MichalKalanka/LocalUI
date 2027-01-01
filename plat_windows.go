package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

func init() { kernel32.NewProc("SetErrorMode").Call(0x8003) }

const createNoWindow = 0x08000000

func hide(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

func dataDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "OwnUI")
}

func findBrowser() string {
	for _, rel := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`, `BraveSoftware\Brave-Browser\Application\brave.exe`} {
		for _, base := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			if b := os.Getenv(base); b != "" {
				if p := filepath.Join(b, rel); exists(p) {
					return p
				}
			}
		}
	}
	return ""
}

func extraBrowserArgs() []string { return nil }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

var (
	shell32       = syscall.NewLazyDLL("shell32.dll")
	shellExecuteW = shell32.NewProc("ShellExecuteW")
	user32        = syscall.NewLazyDLL("user32.dll")
	messageBoxW   = user32.NewProc("MessageBoxW")
	comdlg32      = syscall.NewLazyDLL("comdlg32.dll")
	getOpenFile   = comdlg32.NewProc("GetOpenFileNameW")
	foreground    = user32.NewProc("GetForegroundWindow")
)

func w(s string) uintptr { p, _ := syscall.UTF16PtrFromString(s); return uintptr(unsafe.Pointer(p)) }

func openExternal(u string) error {
	r, _, _ := shellExecuteW.Call(0, w("open"), w(u), 0, 0, 1)
	if r <= 32 {
		return errors.New("Windows could not open the address")
	}
	return nil
}

func fatal(msg string) { messageBoxW.Call(0, w(msg), w("Own UI"), 0x10) }

type openFileName struct {
	size                      uint32
	owner, instance           uintptr
	filter                    *uint16
	customFilter              *uint16
	maxCustom, filterIndex    uint32
	file                      *uint16
	maxFile                   uint32
	fileTitle                 *uint16
	maxFileTitle              uint32
	initialDir, title         *uint16
	flags                     uint32
	fileOffset, fileExtension uint16
	defExt                    *uint16
	custData, hook            uintptr
	templateName              *uint16
	reserved                  uintptr
	reserved2, flagsEx        uint32
}

func pickGGUF() (string, error) {
	filter := utf16.Encode([]rune("GGUF models (*.gguf)\x00*.gguf\x00\x00"))
	buf := make([]uint16, 32768)
	title, _ := syscall.UTF16PtrFromString("Choose a GGUF model")
	o := openFileName{filter: &filter[0], file: &buf[0], maxFile: uint32(len(buf)), title: title, flags: 0x00080000 | 0x1000 | 0x800 | 0x8}
	o.size = uint32(unsafe.Sizeof(o))
	o.owner, _, _ = foreground.Call()
	r, _, _ := getOpenFile.Call(uintptr(unsafe.Pointer(&o)))
	if r == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(buf), nil
}

func openWindow(u, dir string) error {
	exe := findBrowser()
	if exe == "" {
		return openExternal(u)
	}
	return exec.Command(exe, windowArgs(u, dir)...).Start()
}

func windowArgs(u, dir string) []string {
	return []string{"--app=" + strings.TrimSpace(u), "--user-data-dir=" + filepath.Join(dir, "window"), "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync", "--window-size=1200,820"}
}

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	createJob    = kernel32.NewProc("CreateJobObjectW")
	setJobInfo   = kernel32.NewProc("SetInformationJobObject")
	assignToJob  = kernel32.NewProc("AssignProcessToJobObject")
	getDriveType = kernel32.NewProc("GetDriveTypeW")
	job          uintptr
	jobOnce      sync.Once
)

type jobLimits struct {
	perProcessTime, perJobTime int64
	flags                      uint32
	minSet, maxSet             uintptr
	activeProcesses            uint32
	affinity                   uintptr
	priority, scheduling       uint32
	io                         [6]uint64
	memory                     [4]uintptr
}

func dieWithParent(c *exec.Cmd) {
	jobOnce.Do(func() {
		job, _, _ = createJob.Call(0, 0)
		l := jobLimits{flags: 0x2000}
		setJobInfo.Call(job, 9, uintptr(unsafe.Pointer(&l)), unsafe.Sizeof(l))
	})
	joinJob(job, c)
}

func joinJob(job uintptr, c *exec.Cmd) {
	h, err := syscall.OpenProcess(0x0101, false, uint32(c.Process.Pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(h)
	assignToJob.Call(job, uintptr(h))
}

const shellName = "Windows cmd.exe"

func shell(cmd string) *exec.Cmd {
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	c := exec.Command(exe)
	hide(c)
	c.SysProcAttr.CmdLine = `cmd.exe /d /s /c "chcp 65001>nul & ` + cmd + `"`
	return c
}

func treeKiller(c *exec.Cmd) func() {
	j, _, _ := createJob.Call(0, 0)
	joinJob(j, c)
	return func() { kernel32.NewProc("TerminateJobObject").Call(j, 1); c.Process.Kill() }
}

func recycle(p string) error {
	from := append(utf16.Encode([]rune(p)), 0, 0)
	op := struct {
		hwnd, fn uintptr
		from, to *uint16
		flags    uint16
		aborted  int32
		maps     uintptr
		title    *uint16
	}{fn: 3, from: &from[0], flags: 0x40 | 0x10 | 0x4 | 0x400 | 0x4000}
	r, _, _ := shell32.NewProc("SHFileOperationW").Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 || op.aborted != 0 {
		return errors.New("Windows could not delete it")
	}
	return nil
}

func pickFolder() string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole32 := syscall.NewLazyDLL("ole32.dll")
	ole32.NewProc("OleInitialize").Call(0)
	defer ole32.NewProc("OleUninitialize").Call()
	title, _ := syscall.UTF16PtrFromString("Choose the folder where the model may work")
	b := struct {
		owner, root uintptr
		name, title *uint16
		flags       uint32
		fn, param   uintptr
		image       int32
	}{title: title, flags: 0x41}
	b.owner, _, _ = foreground.Call()
	id, _, _ := shell32.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&b)))
	if id == 0 {
		return ""
	}
	defer ole32.NewProc("CoTaskMemFree").Call(id)
	buf := make([]uint16, 32768)
	shell32.NewProc("SHGetPathFromIDListEx").Call(id, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	return syscall.UTF16ToString(buf)
}

func totalRAM() int64 {
	m := struct {
		size, load uint32
		total      uint64
		rest       [6]uint64
	}{}
	m.size = uint32(unsafe.Sizeof(m))
	kernel32.NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&m)))
	return int64(m.total)
}

func drives() (out []string) {
	for c := 'A'; c <= 'Z'; c++ {
		d := string(c) + `:\`
		if t, _, _ := getDriveType.Call(w(d)); t == 2 || t == 3 {
			out = append(out, d)
		}
	}
	return out
}
