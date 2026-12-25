package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ebitengine/purego"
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
