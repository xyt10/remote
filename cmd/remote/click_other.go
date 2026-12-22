//go:build !windows

package main

import "runtime"

// startedByClick: Finder starts the program in a new Terminal window, or as
// an application, and either looks like any other start. The start page is
// the right answer to a bare `remote` on a Mac anyway; on Linux, often a
// server, it is the usage text.
func startedByClick() bool { return runtime.GOOS == "darwin" }
