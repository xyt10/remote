//go:build !windows && !darwin

package host

import (
	"context"
	"testing"
)

func pointerSpace() (x, y, w, h float64) { return 0, 0, 0, 0 }
func pointerPos() (float64, float64)     { return 0, 0 }
func keyIsDown(uint16) bool              { return false }

func waitForEditor(*testing.T) {}
func warmUpEditor(*testing.T)  {}

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	t.Skip("the desktop tests cover Windows and macOS")
	return nil
}

func noSoundCard(error) bool                     { return false }
func playSound(t *testing.T, file string) func() { return func() {} }

func pinWindowVisible(*testing.T) bool { return true }

func editorState() string { return "?" }
