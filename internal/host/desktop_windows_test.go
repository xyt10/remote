//go:build windows

package host

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func pointerSpace() (x, y, w, h float64) {
	sw, sh := screenSize()
	return 0, 0, float64(sw), float64(sh)
}

func pointerPos() (float64, float64) {
	var p struct{ x, y int32 }
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&p)))
	return float64(p.x), float64(p.y)
}

func keyIsDown(code uint16) bool {
	vk := map[uint16]uintptr{42: 0xA0, 29: 0xA2, 97: 0xA3, 54: 0xA1, 183: 0x7C, 103: 0x26}[code]
	r, _, _ := user32.NewProc("GetAsyncKeyState").Call(vk)
	return r&0x8000 != 0
}

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	cmd := exec.CommandContext(ctx, "notepad.exe", file)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() { exec.Command("taskkill", "/F", "/IM", "notepad.exe").Run(); cmd.Wait() }
}

func noSoundCard(err error) bool { return strings.Contains(err.Error(), "no default playback device") }

func playSound(t *testing.T, file string) func() {
	cmd := exec.Command("powershell", "-NoProfile", "-Command", "(New-Object Media.SoundPlayer '"+file+"').PlaySync()")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() { cmd.Process.Kill(); cmd.Wait() }
}

func pinWindowVisible() bool {
	title, _ := windows.UTF16PtrFromString(pinTitle)
	h, _, _ := pinUser32.NewProc("FindWindowW").Call(0, uintptr(unsafe.Pointer(title)))
	v, _, _ := procIsVisible.Call(h)
	m, _, _ := procIsIconic.Call(h)
	return h != 0 && v != 0 && m == 0
}
