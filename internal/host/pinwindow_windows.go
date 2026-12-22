//go:build windows

package host

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pinUser32         = windows.NewLazySystemDLL("user32.dll")
	procMessageBox    = pinUser32.NewProc("MessageBoxW")
	procSetTimer      = pinUser32.NewProc("SetTimer")
	procKillTimer     = pinUser32.NewProc("KillTimer")
	procEnumThreadWnd = pinUser32.NewProc("EnumThreadWindows")
	procPostMessage   = pinUser32.NewProc("PostMessageW")
	procGetClassName  = pinUser32.NewProc("GetClassNameW")
	procIsVisible     = pinUser32.NewProc("IsWindowVisible")
	procIsIconic      = pinUser32.NewProc("IsIconic")
	procGetWindowLong = pinUser32.NewProc("GetWindowLongW")
	procGetForeground = pinUser32.NewProc("GetForegroundWindow")
	procWindowThread  = pinUser32.NewProc("GetWindowThreadProcessId")
	procAttachInput   = pinUser32.NewProc("AttachThreadInput")
	procSetWindowPos  = pinUser32.NewProc("SetWindowPos")
	procShowWindow    = pinUser32.NewProc("ShowWindow")

	procSetForeground    = pinUser32.NewProc("SetForegroundWindow")
	procRegisterHotKey   = pinUser32.NewProc("RegisterHotKey")
	procUnregisterHotKey = pinUser32.NewProc("UnregisterHotKey")

	// Callbacks cannot be freed, so there is one of each; they serve the
	// one window that is open.
	pinCtx    atomic.Pointer[context.Context]
	pinHotKey bool // registered; only for the window's thread
	pinTimer  = sync.OnceValue(func() uintptr {
		update := windows.NewCallback(func(hwnd, _ uintptr) uintptr {
			var class [16]uint16
			procGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
			if windows.UTF16ToString(class[:]) != "#32770" { // a dialog
				return 1
			}
			const wmClose, showNoActivate = 0x10, 4
			if ctx := pinCtx.Load(); ctx != nil && (*ctx).Err() != nil {
				procPostMessage.Call(hwnd, wmClose, 0, 0)
				return 1
			}
			// The first window of a program that was started hidden or
			// minimized, like the service's, is so as well.
			visible, _, _ := procIsVisible.Call(hwnd)
			iconic, _, _ := procIsIconic.Call(hwnd)
			if visible == 0 || iconic != 0 {
				procShowWindow.Call(hwnd, showNoActivate)
			}
			// Windows quietly refuses to put a background program's window on
			// top, unless it shares the input state of the one in front.
			const (
				exStyle, exTopmost         = ^uintptr(19), 8
				topmost                    = ^uintptr(0)
				noSize, noMove, noActivate = 1, 2, 0x10
			)
			if style, _, _ := procGetWindowLong.Call(hwnd, exStyle); style&exTopmost == 0 {
				front, _, _ := procGetForeground.Call()
				me := uintptr(windows.GetCurrentThreadId())
				other, _, _ := procWindowThread.Call(front, 0)
				attached := uintptr(0)
				if other != 0 && other != me {
					attached, _, _ = procAttachInput.Call(me, other, 1)
				}
				if pinHotKey {
					procSetForeground.Call(hwnd)
				}
				procSetWindowPos.Call(hwnd, topmost, 0, 0, 0, 0, noSize|noMove|noActivate)
				if attached != 0 {
					procAttachInput.Call(me, other, 0)
				}
				if style, _, _ := procGetWindowLong.Call(hwnd, exStyle); style&exTopmost == 0 {
					// Not with a console in front: its thread is not the one
					// that owns the window. Whoever has its hot key pressed
					// may come to the front, so press one (F24) for the next
					// time around. That takes the focus, so only as a last
					// resort.
					const noRepeat, vkF24 = 0x4000, 0x87
					if !pinHotKey {
						ok, _, _ := procRegisterHotKey.Call(0, 1, noRepeat, vkF24)
						pinHotKey = ok != 0
					}
					if pinHotKey {
						for _, flags := range []uint32{0, keyUp} {
							in := keyINPUT{typ: inputKeyboard, ki: keybdInput{vk: vkF24, flags: flags}}
							procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(mouseINPUT{}))
						}
					}
				}
			}
			return 1
		})
		return windows.NewCallback(func(_, _, _, _ uintptr) uintptr {
			procEnumThreadWnd.Call(uintptr(windows.GetCurrentThreadId()), update, 0)
			return 0
		})
	})
)

// showPIN opens a message box on the desktop that is showing, the lock
// screen included for the service, and returns when it is closed or ctx
// ends.
func showPIN(ctx context.Context, name, pin string) {
	title, _ := windows.UTF16PtrFromString(pinTitle)
	text, err := windows.UTF16PtrFromString(pinText(name, pin))
	if err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread() // for good: the thread ends with its desktop
		var d desktopFollower
		d.sync()
		pinCtx.Store(&ctx)
		// The message box runs the timer in its own loop.
		id, _, _ := procSetTimer.Call(0, 0, 200, pinTimer())
		const iconInformation, topmost = 0x40, 0x40000
		procMessageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), iconInformation|topmost)
		procKillTimer.Call(0, id)
		if pinHotKey {
			procUnregisterHotKey.Call(0, 1)
			pinHotKey = false
		}
	}()
	<-done
}
