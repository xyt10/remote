//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// clickArgs is what a start without arguments means: the window for a
// double click, the usage text in a terminal. A program started from
// Explorer has a console of its own; one started from a terminal shares the
// terminal's.
func clickArgs() []string {
	var pids [4]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n != 1 {
		return nil
	}
	// Start again with a console that does not show, which the system's tools
	// can use as well, and let this one go.
	if exe, err := os.Executable(); err == nil {
		cmd := exec.Command(exe, "start", "-log")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		if cmd.Start() == nil {
			// Only a program that may put its window in front can pass this on.
			windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(uintptr(cmd.Process.Pid))
			os.Exit(0)
		}
	}
	return []string{"start"}
}

// tell is for programs without a terminal.
func tell(s string) {
	text, _ := windows.UTF16PtrFromString(s)
	title, _ := windows.UTF16PtrFromString("Remote")
	windows.MessageBox(0, text, title, windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}
