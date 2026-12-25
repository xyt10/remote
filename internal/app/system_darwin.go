package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/hajimehoshi/ebiten/v2"
)

func systemDark() bool {
	out, _ := exec.Command("defaults", "read", "-g", "AppleInterfaceStyle").Output()
	return strings.TrimSpace(string(out)) == "Dark"
}

func downloadsDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads")
}

var hookedKeys = make(chan keyEvent, 64)

// catchTab puts ⌘ with Tab or the key above it into hookedKeys while the
// system does not use them. The window would not get them: AppKit keeps them.
var catchTab = sync.OnceFunc(func() {
	const (
		keyDown, keyUp = 10, 11
		command        = 1 << 20
	)
	codes := map[uint16]uint16{48: kTab, 50: 41}
	down := map[uint16]bool{}
	sel := objc.RegisterName
	block := objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
		key := uint16(event.Send(sel("keyCode")))
		code := codes[key]
		if code == 0 {
			return event
		}
		press := event.Send(sel("type")) == keyDown
		if press && (!systemKeysOff.Load() || uint(event.Send(sel("modifierFlags")))&command == 0) || !press && !down[key] {
			return event
		}
		if press != down[key] { // else it repeats
			down[key] = press
			select {
			case hookedKeys <- keyEvent{code, press}:
			default:
			}
		}
		return 0
	})
	objc.ID(objc.GetClass("NSEvent")).Send(sel("addLocalMonitorForEventsMatchingMask:handler:"), 1<<keyDown|1<<keyUp, block)
})

// The window server's switches for the system's own shortcuts.
var hotKeys = sync.OnceValue(func() (k struct{ connection, mode, isOn, set uintptr }) {
	var libs []uintptr
	for _, p := range []string{"/System/Library/PrivateFrameworks/SkyLight.framework/SkyLight", "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"} {
		if lib, err := purego.Dlopen(p, purego.RTLD_LAZY|purego.RTLD_GLOBAL); err == nil {
			libs = append(libs, lib)
		}
	}
	find := func(name string) uintptr {
		for _, lib := range libs {
			if f, err := purego.Dlsym(lib, name); err == nil {
				return f
			}
		}
		return 0
	}
	k.connection, k.mode = find("CGSMainConnectionID"), find("CGSSetGlobalHotKeyOperatingMode")
	k.isOn, k.set = find("CGSIsSymbolicHotKeyEnabled"), find("CGSSetSymbolicHotKeyEnabled")
	return k
})

// The Dock's: ⌘ Tab, ⌘ ⇧ Tab, and ⌘ with the key above Tab.
var dockKeys = []uintptr{1, 2, 6}

// The Dock's keys stay off when a program that switched them off dies, until
// somebody signs out. This file says that it was us.
var dockKeysOff = filepath.Join(os.TempDir(), "remote-dock-keys-off")

// hookKeys keeps the system from using shortcuts such as ⌘ Tab and ⌘ Space
// itself. Most keys then arrive the normal way, so it returns false.
func hookKeys(on bool) bool {
	if on == systemKeysOff.Load() {
		return !on
	}
	systemKeysOff.Store(on)
	if on {
		ebiten.RunOnMainThread(catchTab)
	}
	k := hotKeys()
	if k.connection != 0 && k.mode != 0 {
		c, _, _ := purego.SyscallN(k.connection)
		off := uintptr(0)
		if on {
			off = 1
		}
		purego.SyscallN(k.mode, c, off)
	}
	if k.isOn == 0 || k.set == 0 {
		return !on
	}
	if !on {
		restoreDockKeys()
		return true
	}
	for _, key := range dockKeys { // somebody may not want to have them at all
		if is, _, _ := purego.SyscallN(k.isOn, key); is&0xff == 0 {
			return false
		}
	}
	if os.WriteFile(dockKeysOff, nil, 0o600) == nil {
		for _, key := range dockKeys {
			purego.SyscallN(k.set, key, 0)
		}
	}
	return false
}

func restoreDockKeys() {
	if _, err := os.Stat(dockKeysOff); err != nil {
		return
	}
	if k := hotKeys(); k.set != 0 {
		for _, key := range dockKeys {
			purego.SyscallN(k.set, key, 1)
		}
	}
	os.Remove(dockKeysOff)
}

var systemKeysOff atomic.Bool

func pickFiles(title string) ([]string, error) {
	script := `set out to ""
repeat with f in (choose file with prompt "` + title + `" with multiple selections allowed)
set out to out & POSIX path of f & linefeed
end repeat
return out`
	out, err := exec.Command("osascript", "-e", "tell application \"System Events\" to activate", "-e", script).Output()
	if e, ok := err.(*exec.ExitError); ok {
		if strings.Contains(string(e.Stderr), "-128") { // cancelled
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' }), nil
}

// onSystemQuit lets the system end the program, when somebody signs out,
// restarts or quits it from the Dock, and calls f before. The window library
// closes the window as well but answers no, which stops the others.
func onSystemQuit(f func()) {
	restoreDockKeys() // after a crash
	lib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return
	}
	replace, err := purego.Dlsym(lib, "class_replaceMethod")
	class := objc.GetClass("GLFWApplicationDelegate")
	if err != nil || class == 0 {
		return
	}
	const terminateNow = 1
	answer := objc.NewIMP(func(objc.ID, objc.SEL, objc.ID) uintptr {
		hookKeys(false)
		f()
		return terminateNow
	})
	types := []byte("Q@:@\x00")
	purego.SyscallN(replace, uintptr(class), uintptr(objc.RegisterName("applicationShouldTerminate:")), uintptr(answer), uintptr(unsafe.Pointer(&types[0])))
	runtime.KeepAlive(types)
}
