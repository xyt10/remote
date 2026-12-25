//go:build !windows && !darwin && !desktop

package app

// Available tells whether this program has a window of its own.
const Available = false

// Run needs a program built with the window.
func Run(Options) error { return ErrNoWindow }
