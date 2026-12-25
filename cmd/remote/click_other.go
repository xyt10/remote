//go:build !windows

package main

import "github.com/xyt10/remote/internal/app"

// clickArgs is what a start without arguments means. On a Mac it is the
// window: Remote.app is started that way. On Linux, often a server, it is the
// usage text, unless the program was made for a desktop.
func clickArgs() []string {
	if app.Available {
		return []string{"start"}
	}
	return nil
}

// tell is for programs without a terminal.
func tell(string) {}
