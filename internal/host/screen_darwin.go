//go:build darwin

package host

// screenSize returns the main display size in pixels (what screen capture
// delivers; twice the point size on Retina displays).
func screenSize() (int, int) {
	if loadCG() != nil {
		return 0, 0
	}
	id := cgMainDisplayID()
	mode := cgDisplayCopyDisplayMode(id)
	if mode == 0 {
		return int(cgDisplayPixelsWide(id)), int(cgDisplayPixelsHigh(id))
	}
	defer cgDisplayModeRelease(mode)
	return int(cgDisplayModeGetPixelWidth(mode)), int(cgDisplayModeGetPixelHeight(mode))
}
