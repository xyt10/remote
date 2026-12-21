//go:build windows

package host

func init() {
	// Work in physical pixels on scaled (high DPI) displays, so screen sizes
	// and pointer mapping match what ffmpeg captures.
	if p := user32.NewProc("SetProcessDpiAwarenessContext"); p.Find() == nil {
		const perMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
		if r, _, _ := p.Call(perMonitorAwareV2); r != 0 {
			return
		}
	}
	if p := user32.NewProc("SetProcessDPIAware"); p.Find() == nil {
		p.Call()
	}
}

// screenSize returns the primary monitor size in pixels.
func screenSize() (int, int) {
	return int(metric(smCxScreen)), int(metric(smCyScreen))
}
