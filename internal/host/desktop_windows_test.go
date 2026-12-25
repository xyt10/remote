//go:build windows

package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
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

// warmUpEditor starts the editor once before it counts. The Notepad of a new
// Windows 11 is busy for seconds after its very first keys. It works through
// them later, and looks only then whether Ctrl or Shift is down: a shortcut
// becomes a letter, with a real keyboard, too.
func warmUpEditor(t *testing.T) {
	file := filepath.Join(t.TempDir(), "first.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := openEditor(t, context.Background(), file)
	defer stop()
	time.Sleep(3 * time.Second)
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: 35, Down: true})
	inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: 35})
	inj.Inject(&stream.InputEvent{Type: stream.InputText, Text: "你好 😀"})
	time.Sleep(5 * time.Second)
	waitForEditor(t)
}

func openEditor(t *testing.T, ctx context.Context, file string) func() {
	// The Notepad of Windows 11 opens the tabs again that it had when it was
	// killed, and the text may end up in one of those. It lives on for a
	// moment after taskkill and holds the files that remember the tabs.
	var left error
	if !eventually(15*time.Second, func() bool {
		left = nil
		exec.Command("taskkill", "/F", "/IM", "notepad.exe").Run()
		tabs, _ := filepath.Glob(filepath.Join(os.Getenv("LOCALAPPDATA"), "Packages", "Microsoft.WindowsNotepad_*", "LocalState", "*State", "*.bin"))
		for _, f := range tabs {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				left = err
			}
		}
		return left == nil
	}) {
		t.Errorf("the last Notepad does not go away: %v", left)
	}
	cmd := exec.CommandContext(ctx, "notepad.exe", file)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The one of Windows 11 can take long to start the first time.
	if !eventually(40*time.Second, func() bool {
		className := func(hwnd uintptr) string {
			var class [32]uint16
			procGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
			return windows.UTF16ToString(class[:])
		}
		front, _, _ := procGetForeground.Call()
		// Its window is there well before the text box is.
		return className(front) == "Notepad" && strings.Contains(className(focusedWindow()), "Edit")
	}) {
		t.Error("Notepad does not come to the front, ready for text")
	}
	return func() { exec.Command("taskkill", "/F", "/IM", "notepad.exe").Run(); cmd.Wait() }
}

// waitForEditor waits until Notepad has time for keys (see warmUpEditor).
func waitForEditor(t *testing.T) {
	start, quick, slowest := time.Now(), 0, time.Duration(0)
	for quick < 10 && time.Since(start) < 20*time.Second {
		asked := time.Now()
		waitForApp(focusedWindow(), true) // three pauses of 8 ms, usually 16
		took := time.Since(asked)
		slowest = max(slowest, took)
		if quick++; took > 100*time.Millisecond {
			quick = 0
		}
	}
	t.Logf("the editor was ready after %v, the longest wait for an answer was %v", time.Since(start).Round(time.Millisecond), slowest.Round(time.Millisecond))
}

// editorState tells which window is in front and has the focus, and how much
// text is in each of its text boxes (the new Notepad has one for every tab).
func editorState() string {
	class := func(h uintptr) string {
		var c [64]uint16
		procGetClassName.Call(h, uintptr(unsafe.Pointer(&c[0])), uintptr(len(c)))
		return windows.UTF16ToString(c[:])
	}
	length := func(h uintptr) int {
		const wmGetTextLength, abortIfHung = 0x0E, 2
		var n uintptr
		if r, _, _ := procSendMessageTimeout.Call(h, wmGetTextLength, 0, 0, abortIfHung, 1000, uintptr(unsafe.Pointer(&n))); r == 0 {
			return -1
		}
		return int(n)
	}
	front, _, _ := procGetForeground.Call()
	focus := focusedWindow()
	var title [200]uint16
	user32.NewProc("GetWindowTextW").Call(front, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
	s := fmt.Sprintf("front %#x %s %q, focus %#x %s", front, class(front), windows.UTF16ToString(title[:]), focus, class(focus))
	windows.EnumChildWindows(windows.HWND(front), windows.NewCallback(func(h, _ uintptr) uintptr {
		if c := class(h); strings.Contains(c, "Edit") {
			visible, _, _ := procIsVisible.Call(h)
			s += fmt.Sprintf("; %#x %s visible %d, %d characters", h, c, visible, length(h))
		}
		return 1
	}), nil)
	return s
}

func noSoundCard(err error) bool { return strings.Contains(err.Error(), "no default playback device") }

func playSound(t *testing.T, file string) func() {
	cmd := exec.Command("powershell", "-NoProfile", "-Command", "(New-Object Media.SoundPlayer '"+file+"').PlaySync()")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() { cmd.Process.Kill(); cmd.Wait() }
}

// pinWindowVisible: nothing covers the middle of the window.
func pinWindowVisible(t *testing.T) bool {
	title, _ := windows.UTF16PtrFromString(pinTitle)
	h, _, _ := pinUser32.NewProc("FindWindowW").Call(0, uintptr(unsafe.Pointer(title)))
	visible, _, _ := procIsVisible.Call(h)
	iconic, _, _ := procIsIconic.Call(h)
	var r struct{ l, t, r, b int32 }
	pinUser32.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&r)))
	x, y := (r.l+r.r)/2, (r.t+r.b)/2
	point := []uintptr{uintptr(uint64(uint32(x)) | uint64(uint32(y))<<32)}
	if unsafe.Sizeof(h) == 4 {
		point = []uintptr{uintptr(x), uintptr(y)}
	}
	at, _, _ := pinUser32.NewProc("WindowFromPoint").Call(point...)
	const root = 2
	top, _, _ := pinUser32.NewProc("GetAncestor").Call(at, root)
	style, _, _ := pinUser32.NewProc("GetWindowLongW").Call(h, ^uintptr(19)) // GWL_EXSTYLE
	front, _, _ := procGetForeground.Call()
	t.Logf("window in front: %#x", front)
	t.Logf("window %#x visible %d iconic %d at %v, extended style %#x, on top there: %#x", h, visible, iconic, r, uint32(style), top)
	return h != 0 && visible != 0 && iconic == 0 && top == h
}

// Some programs are slow at taking in text, above all when just started.
func TestDesktopTypingAgain(t *testing.T) {
	needDesktop(t)
	for range 25 {
		t.Run("", TestDesktopTyping)
	}
}
