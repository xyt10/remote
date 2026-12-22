//go:build !windows && !darwin

package e2e

import "testing"

func secureDesktop() bool               { return false }
func signInUser(*testing.T) string      { return "" }
func leaveAgain(*testing.T)             {}
func secondHost(*testing.T)             {}
func onConsole() bool                   { return true }
func leaveConsole(*testing.T)           {}
func testGamepad(*testing.T, func(any)) {}
func setUpUAC(*testing.T) bool          { return false }
func openUAC(*testing.T)                {}
func uacDone() bool                     { return false }
func uacLog() string                    { return "" }
