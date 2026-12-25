//go:build !windows && !darwin

package window

// Run shows the window until it is closed. It has to be called from the main
// goroutine, locked to the main thread.
func Run(Options) error { return ErrUnsupported }
