//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

func appBrowsers() []string {
	if runtime.GOOS == "darwin" {
		return nil // every supported macOS has what our own window needs
	}
	return []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "microsoft-edge-stable", "microsoft-edge", "brave-browser"}
}

func noConsole(*exec.Cmd) {}
func allowFront(int)      {}
