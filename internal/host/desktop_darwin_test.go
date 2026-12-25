//go:build darwin

package host

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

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

// keyIsDown asks macOS for its idea of the keyboard. Its per-key table only
// knows the left modifiers; what applications see of any modifier is in the
// flags, with a bit for the side.
func keyIsDown(code uint16) bool {
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		panic(err)
	}
	if want, ok := modFlags[code]; ok {
		var flags func(src int32) uint64
		purego.RegisterLibFunc(&flags, cg, "CGEventSourceFlagsState")
		return flags(1 /* the hardware */)&want == want
	}
	var state func(src int32, key uint16) bool
	purego.RegisterLibFunc(&state, cg, "CGEventSourceKeyState")
	return state(1 /* the hardware */, macKeys[code])
}

func waitForEditor(*testing.T) {}
func warmUpEditor(*testing.T)  {}

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	if out, err := exec.CommandContext(ctx, "open", "-a", "TextEdit", file).CombinedOutput(); err != nil {
		t.Fatalf("open TextEdit: %v %s", err, out)
	}
	if !eventually(time.Minute, func() bool {
		app, _ := exec.Command("lsappinfo", "front").Output()
		name, _ := exec.Command("lsappinfo", "info", "-only", "name", strings.TrimSpace(string(app))).Output()
		return strings.Contains(string(name), "TextEdit")
	}) {
		t.Fatal("TextEdit did not come to the front")
	}
	return func() { exec.Command("killall", "TextEdit").Run() }
}

func noSoundCard(error) bool { return false }

func playSound(t *testing.T, file string) func() {
	devs, _ := exec.Command("system_profiler", "SPAudioDataType").Output()
	t.Logf("%s", devs)
	cmd := exec.Command("afplay", file)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() { cmd.Process.Kill(); t.Logf("afplay: %v %s", cmd.Wait(), out.String()) }
}

func pinWindowVisible(*testing.T) bool { return true } // see the picture

func editorState() string { return "?" }
