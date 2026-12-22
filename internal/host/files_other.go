//go:build !windows

package host

func driveRoots() []string { return []string{"/"} }
