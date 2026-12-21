//go:build !windows && !darwin

package host

import "github.com/kbinani/screenshot"

// screenSize returns the size of the primary display, if it can be read.
func screenSize() (w, h int) {
	defer func() {
		if recover() != nil {
			w, h = 0, 0
		}
	}()
	if screenshot.NumActiveDisplays() == 0 {
		return 0, 0
	}
	b := screenshot.GetDisplayBounds(0)
	return b.Dx(), b.Dy()
}
