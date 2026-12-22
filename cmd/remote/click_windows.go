//go:build windows

package main

import (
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
	if n == 1 {
		return []string{"start"}
	}
	return nil
}
