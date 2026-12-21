//go:build !windows && !darwin

package host

import (
	"fmt"
	"image"

	"github.com/kbinani/screenshot"

	"github.com/xyt10/remote/internal/stream"
)

// On Linux the default capture is the whole X screen, as before.
const defaultIsPrimary = false

// listDisplays lists the X screen's monitors (Xinerama).
func listDisplays() (out []display) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	n := screenshot.NumActiveDisplays()
	var desk image.Rectangle
	for i := 0; i < n; i++ {
		desk = desk.Union(screenshot.GetDisplayBounds(i))
	}
	for i := 0; i < n; i++ {
		b := screenshot.GetDisplayBounds(i)
		out = append(out, display{
			Display: stream.Display{Name: fmt.Sprintf("Monitor %d", i+1), X: b.Min.X, Y: b.Min.Y, W: b.Dx(), H: b.Dy(), Primary: i == 0},
			index:   i, desk: desk,
		})
	}
	return out
}
