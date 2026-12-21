//go:build windows

package main

import "golang.org/x/sys/windows"

// hideConsole detaches from the console window the task was started with.
func hideConsole() {
	windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
}
