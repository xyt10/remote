//go:build !windows

package main

import "runtime"

// clickArgs is what a start without arguments means. On a Mac it is the
// start page: Remote.app is started that way. If the page has to go to a
// browser there is no window to close, so it ends by itself some time after
// the last page was closed. On Linux, often a server, it is the usage text.
func clickArgs() []string {
	if runtime.GOOS == "darwin" {
		return []string{"start", "-idle", "10m"}
	}
	return nil
}
