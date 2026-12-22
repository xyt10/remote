//go:build !linux && !windows && !darwin

package host

func newClipboard() Clipboard { return nil }
