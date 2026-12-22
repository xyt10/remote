//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// startedByClick: a program started from Explorer has a console of its own;
// one started from a terminal shares the terminal's.
func startedByClick() bool {
	var pids [4]uint32
	n, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}
