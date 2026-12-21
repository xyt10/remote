package host

import (
	"image"

	"github.com/xyt10/remote/internal/stream"
)

// display is one monitor plus what capture and input need to target it.
type display struct {
	stream.Display
	index   int             // Windows: DXGI output index; macOS: avfoundation "Capture screen N"
	adapter int             // Windows: DXGI adapter of the output (ddagrab only reaches adapter 0)
	id      uint32          // macOS: CGDirectDisplayID
	pt      [4]float64      // macOS: bounds in points (x, y, w, h), the unit of mouse events
	desk    image.Rectangle // Linux: the whole X screen, which the absolute pointer spans
}

// publicDisplays is what the client is told about.
func publicDisplays(ds []display) []stream.Display {
	out := make([]stream.Display, len(ds))
	for i, d := range ds {
		out[i] = d.Display
	}
	return out
}

// pickDisplay resolves a client's choice: n is 1-based; 0 (or a display that
// is gone) means the platform default, the primary monitor, except on Linux
// where the default capture is the whole X screen.
func pickDisplay(ds []display, n int) *display {
	if n >= 1 && n <= len(ds) {
		return &ds[n-1]
	}
	if !defaultIsPrimary {
		return nil
	}
	for i := range ds {
		if ds[i].Primary {
			return &ds[i]
		}
	}
	return nil
}

// displaySetter is implemented by injectors that can aim the absolute
// pointer at one monitor (nil: the default).
type displaySetter interface {
	setDisplay(d *display)
}
