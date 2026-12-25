//go:build windows

package main

import (
	"os"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// clickArgs is what a start without arguments means: the start page for a
// double click, the usage text in a terminal. A program started from
// Explorer has a console of its own; one started from a terminal shares the
// terminal's.
func clickArgs() []string {
	var pids [4]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n != 1 {
		return nil
	}
	// The start page has a window of its own. Start again with a console that
	// does not show, which the system's tools can use as well, and let this
	// one go. If the page has to go to a browser there is nothing to close,
	// so it ends by itself some time after the last page.
	args := []string{"start", "-idle", "10m", "-log"}
	if exe, err := os.Executable(); err == nil {
		cmd := exec.Command(exe, args...)
		noConsole(cmd)
		if cmd.Start() == nil {
			allowFront(cmd.Process.Pid)
			os.Exit(0)
		}
	}
	return []string{"start"}
}
