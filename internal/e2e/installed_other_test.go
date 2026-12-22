//go:build !windows

package e2e

import (
	"os/exec"
	"strings"
	"testing"
)

// secureDesktop tells whether the screen is locked (macOS).
func secureDesktop() bool {
	out, _ := exec.Command("ioreg", "-n", "Root", "-d1", "-a").Output()
	_, after, ok := strings.Cut(string(out), "<key>CGSSessionScreenIsLocked</key>")
	return ok && strings.HasPrefix(strings.TrimSpace(after), "<true/>")
}

func onConsole() bool                   { return true }
func leaveConsole(*testing.T)           {}
func testGamepad(*testing.T, func(any)) {}
func setUpUAC(*testing.T) bool          { return false }
func openUAC(*testing.T)                {}
func uacDone() bool                     { return false }
func uacLog() string                    { return "" }
