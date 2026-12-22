//go:build !windows && !darwin

package host

import (
	"context"
	"testing"
)

func pointerSpace() (x, y, w, h float64) { return 0, 0, 0, 0 }
func pointerPos() (float64, float64)     { return 0, 0 }
func keyIsDown(uint16) bool              { return false }

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	t.Skip("the desktop tests cover Windows and macOS")
	return nil
}
