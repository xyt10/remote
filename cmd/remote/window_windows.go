package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// appBrowsers: Edge, for a Windows that has it but no WebView2.
func appBrowsers() []string {
	var out []string
	for _, v := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		if dir := os.Getenv(v); dir != "" {
			out = append(out, filepath.Join(dir, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	return out
}

func noConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

// allowFront lets another process put its window in front. Only a program
// that may do so itself can pass this on.
func allowFront(pid int) {
	windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(uintptr(pid))
}
