package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

func systemDark() bool {
	out, _ := exec.Command("defaults", "read", "-g", "AppleInterfaceStyle").Output()
	return strings.TrimSpace(string(out)) == "Dark"
}

func downloadsDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads")
}

var hookedKeys = make(chan keyEvent)

var hotKeys = sync.OnceValue(func() func(on bool) {
	lib, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil
	}
	conn, err1 := purego.Dlsym(lib, "CGSMainConnectionID")
	mode, err2 := purego.Dlsym(lib, "CGSSetGlobalHotKeyOperatingMode")
	if err1 != nil || err2 != nil {
		return nil
	}
	return func(on bool) {
		m := uintptr(1) // disabled
		if on {
			m = 0
		}
		c, _, _ := purego.SyscallN(conn)
		purego.SyscallN(mode, c, m)
	}
})

// hookKeys keeps the system from using shortcuts such as ⌘ Tab and ⌘ Space
// itself. The keys then arrive the normal way, so it returns false.
func hookKeys(on bool) bool {
	if on != systemKeysOff {
		if f := hotKeys(); f != nil {
			f(!on)
			systemKeysOff = on
		}
	}
	return !on
}

var systemKeysOff bool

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
		f()
		return terminateNow
	})
	types := []byte("Q@:@\x00")
	purego.SyscallN(replace, uintptr(class), uintptr(objc.RegisterName("applicationShouldTerminate:")), uintptr(answer), uintptr(unsafe.Pointer(&types[0])))
	runtime.KeepAlive(types)
}
