//go:build !windows && !darwin

package host

// showPIN: on Linux the PIN is in the log and on the local admin page.
func showPIN(name, pin string) {}
