//go:build darwin

package host

import (
	"fmt"

	"github.com/xyt10/remote/internal/stream"
)

const defaultIsPrimary = true

// listDisplays lists the active displays in CGGetActiveDisplayList order,
// which is the order of ffmpeg avfoundation's "Capture screen N" devices.
func listDisplays() []display {
	if loadCG() != nil {
		return nil
	}
	var ids [16]uint32
	var n uint32
	if cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n) != 0 {
		return nil
	}
	main := cgMainDisplayID()
	var out []display
	for i := 0; i < int(n) && i < len(ids); i++ {
		id := ids[i]
		b := cgDisplayBounds(id)
		w, h := int(b.Size.W), int(b.Size.H)
		if mode := cgDisplayCopyDisplayMode(id); mode != 0 {
			w, h = int(cgDisplayModeGetPixelWidth(mode)), int(cgDisplayModeGetPixelHeight(mode))
			cgDisplayModeRelease(mode)
		}
		out = append(out, display{
			Display: stream.Display{Name: fmt.Sprintf("Display %d", i+1), X: int(b.Origin.X), Y: int(b.Origin.Y), W: w, H: h, Primary: id == main},
			index:   i, id: id, pt: [4]float64{b.Origin.X, b.Origin.Y, b.Size.W, b.Size.H},
		})
	}
	return out
}
