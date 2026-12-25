package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	setWindowsHookEx    = user32.NewProc("SetWindowsHookExW")
	unhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	callNextHookEx      = user32.NewProc("CallNextHookEx")
	getMessage          = user32.NewProc("GetMessageW")
	postThreadMessage   = user32.NewProc("PostThreadMessageW")
	getForegroundWindow = user32.NewProc("GetForegroundWindow")
	getOpenFileName     = windows.NewLazySystemDLL("comdlg32.dll").NewProc("GetOpenFileNameW")
)

func systemDark() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && v == 0
}

func downloadsDir() string {
	if p, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0); err == nil {
		return p
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads")
}

// ---- all keys ----

// A keyboard hook gets the keys that Windows would keep for itself, such as
// Alt+Tab and the Windows key.

var (
	hookedKeys = make(chan keyEvent, 256)
	hookThread uint32
	hookDown   [256]atomic.Bool
	hookProc   = windows.NewCallback(onKey)
)

type kbdHook struct {
	vk, scan, flags, time uint32
	extra                 uintptr
}

// extendedKeys: PC scan codes after E0 to Linux codes; the others below 0x59
// are the same.
var extendedKeys = map[uint32]uint16{
	0x1c: 96, 0x1d: 97, 0x35: 98, 0x37: 99, 0x38: 100, 0x47: 102, 0x48: 103, 0x49: 104, 0x4b: 105, 0x4d: 106,
	0x4f: 107, 0x50: 108, 0x51: 109, 0x52: 110, 0x53: 111, 0x5b: 125, 0x5c: 126, 0x5d: 127, 0x45: 69,
	0x20: 113, 0x2e: 114, 0x30: 115, 0x10: 165, 0x19: 163, 0x22: 164, 0x24: 166,
}

func onKey(code int32, msg uintptr, k *kbdHook) uintptr {
	if code == 0 {
		var c uint16
		switch {
		case k.vk == 0x13: // Pause has a code of its own
			c = 119
		case k.flags&1 != 0:
			c = extendedKeys[k.scan&0xff]
		case k.scan > 0 && k.scan < 0x59:
			c = uint16(k.scan)
		case k.scan >= 0x64 && k.scan <= 0x6e: // F13 to F23
			c = uint16(k.scan) - 0x64 + 183
		}
		up := k.flags&0x80 != 0
		if c != 0 && int(c) < len(hookDown) {
			if up && !hookDown[c].Swap(false) {
				// It went down before the hook was there: let its end pass.
				r, _, _ := callNextHookEx.Call(0, uintptr(code), msg, uintptr(unsafe.Pointer(k)))
				return r
			}
			if !up {
				hookDown[c].Store(true)
			}
			select {
			case hookedKeys <- keyEvent{c, !up}:
			default:
			}
			return 1
		}
	}
	r, _, _ := callNextHookEx.Call(0, uintptr(code), msg, uintptr(unsafe.Pointer(k)))
	return r
}

func hookKeys(on bool) bool {
	if !on {
		if hookThread != 0 {
			postThreadMessage.Call(uintptr(hookThread), 0x12, 0, 0) // WM_QUIT
			hookThread = 0
		}
		return true
	}
	ready := make(chan uint32)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		for i := range hookDown {
			hookDown[i].Store(false)
		}
		h, _, _ := setWindowsHookEx.Call(13, hookProc, 0, 0) // WH_KEYBOARD_LL
		if h == 0 {
			ready <- 0
			return
		}
		defer unhookWindowsHookEx.Call(h)
		var m [12]uintptr
		ready <- windows.GetCurrentThreadId()
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				return
			}
		}
	}()
	hookThread = <-ready
	return hookThread != 0
}

// ---- choosing files ----

type openFileName struct {
	size                      uint32
	owner, instance           uintptr
	filter, customFilter      *uint16
	maxCustFilter, filterIdx  uint32
	file                      *uint16
	maxFile                   uint32
	fileTitle                 *uint16
	maxFileTitle              uint32
	initialDir, title         *uint16
	flags                     uint32
	fileOffset, fileExtension uint16
	defExt                    *uint16
	custData, hook            uintptr
	templateName              *uint16
	pvReserved                uintptr
	dwReserved, flagsEx       uint32
}

func pickFiles(title string) ([]string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	buf := make([]uint16, 64<<10)
	o := &openFileName{file: &buf[0], maxFile: uint32(len(buf)), title: windows.StringToUTF16Ptr(title),
		flags: 0x80000 | 0x200 | 0x1000 | 0x800 | 0x8} // explorer style, several, must exist, keep the current directory
	o.size = uint32(unsafe.Sizeof(*o))
	o.owner, _, _ = getForegroundWindow.Call()
	if r, _, _ := getOpenFileName.Call(uintptr(unsafe.Pointer(o))); r == 0 {
		if e, _, _ := windows.NewLazySystemDLL("comdlg32.dll").NewProc("CommDlgExtendedError").Call(); e == 0x3003 {
			return nil, errors.New("一次选的文件太多了")
		}
		return nil, nil // cancelled
	}
	var parts []string
	for at := 0; at < len(buf) && buf[at] != 0; {
		s := windows.UTF16ToString(buf[at:])
		parts = append(parts, s)
		for at < len(buf) && buf[at] != 0 {
			at++
		}
		at++
	}
	if len(parts) < 2 {
		return parts, nil
	}
	for i := range parts[1:] { // the first is the directory
		parts[i+1] = filepath.Join(parts[0], parts[i+1])
	}
	return parts[1:], nil
}

// onSystemQuit is for the Mac.
func onSystemQuit(func()) {}
