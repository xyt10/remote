//go:build darwin

package host

import (
	"context"
	"os/exec"
	"testing"

	"github.com/ebitengine/purego"
)

func pointerSpace() (x, y, w, h float64) {
	w, h = mainDisplayPoints()
	return 0, 0, w, h
}

func pointerPos() (float64, float64) {
	ev := cgEventCreate(0)
	defer cfRelease(ev)
	p := cgEventGetLocation(ev)
	return p.X, p.Y
}

func keyIsDown(code uint16) bool {
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		panic(err)
	}
	var state func(src int32, key uint16) bool
	purego.RegisterLibFunc(&state, cg, "CGEventSourceKeyState")
	return state(cgEventSourceHIDState, macKeys[code])
}

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	if out, err := exec.CommandContext(ctx, "open", "-a", "TextEdit", file).CombinedOutput(); err != nil {
		t.Fatalf("open TextEdit: %v %s", err, out)
	}
	return func() { exec.Command("killall", "TextEdit").Run() }
}

func noSoundCard(error) bool { return false }

func playSound(t *testing.T, file string) func() {
	cmd := exec.Command("afplay", file)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() { cmd.Process.Kill(); cmd.Wait() }
}
