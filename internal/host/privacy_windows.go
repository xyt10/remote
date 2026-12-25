//go:build windows

package host

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Privacy: a black window over all monitors that screen capture leaves out.
// The mouse goes through it, and what the computer's own mouse and keyboard
// do is dropped; input that a program made, such as ours, passes.

var (
	privGdi32                = windows.NewLazySystemDLL("gdi32.dll")
	procGetStockObject       = privGdi32.NewProc("GetStockObject")
	procSetTextColor         = privGdi32.NewProc("SetTextColor")
	procSetBkMode            = privGdi32.NewProc("SetBkMode")
	procCreateFont           = privGdi32.NewProc("CreateFontW")
	procSelectObject         = privGdi32.NewProc("SelectObject")
	procDeleteObject         = privGdi32.NewProc("DeleteObject")
	procRegisterClassEx      = user32.NewProc("RegisterClassExW")
	procCreateWindowEx       = user32.NewProc("CreateWindowExW")
	procDestroyWindow        = user32.NewProc("DestroyWindow")
	procDefWindowProc        = user32.NewProc("DefWindowProcW")
	procGetMessage           = user32.NewProc("GetMessageW")
	procDispatchMessage      = user32.NewProc("DispatchMessageW")
	procPostThreadMessage    = user32.NewProc("PostThreadMessageW")
	procSetLayeredAttributes = user32.NewProc("SetLayeredWindowAttributes")
	procSetDisplayAffinity   = user32.NewProc("SetWindowDisplayAffinity")
	procSetWindowsHookEx     = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx  = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx       = user32.NewProc("CallNextHookEx")
	procBeginPaint           = user32.NewProc("BeginPaint")
	procEndPaint             = user32.NewProc("EndPaint")
	procDrawText             = user32.NewProc("DrawTextW")
	procGetClientRect        = user32.NewProc("GetClientRect")
)

// canPrivacy: leaving a window out of captures came with Windows 10 2004.
func canPrivacy() bool { return windows.RtlGetVersion().BuildNumber >= 19041 }

const privacyText = "这台电脑正在被远程使用，屏幕已隐藏"

type paintStruct struct {
	hdc         uintptr
	erase       int32
	rect        [4]int32
	restore     int32
	incUpdate   int32
	rgbReserved [32]byte
}

var privacyClass = sync.OnceValues(func() (*uint16, error) {
	proc := windows.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		const wmPaint, wmTimer = 0x0f, 0x113
		switch msg {
		case wmPaint:
			var ps paintStruct
			dc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			var r [4]int32
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
			face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
			height := int32(-28)
			font, _, _ := procCreateFont.Call(uintptr(height), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
			old, _, _ := procSelectObject.Call(dc, font)
			procSetTextColor.Call(dc, 0x808080)
			procSetBkMode.Call(dc, 1)
			// Once on the main monitor, which begins at 0, 0 of the desktop.
			x, y := metric(smXVirtualScreen), metric(smYVirtualScreen)
			r = [4]int32{-x, -y, -x + metric(smCxScreen), -y + metric(smCyScreen)}
			text, _ := windows.UTF16FromString(privacyText)
			procDrawText.Call(dc, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1), uintptr(unsafe.Pointer(&r)), 1|4|0x20) // centred, one line
			procSelectObject.Call(dc, old)
			procDeleteObject.Call(font)
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		case wmTimer:
			coverDesktop(hwnd)
			return 0
		}
		r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
		return r
	})
	name, _ := windows.UTF16PtrFromString("RemotePrivacy")
	black, _, _ := procGetStockObject.Call(4)
	c := struct {
		size, style                        uint32
		proc                               uintptr
		clsExtra, wndExtra                 int32
		instance, icon, cursor, background uintptr
		menu, class                        *uint16
		iconSm                             uintptr
	}{proc: proc, background: black, class: name}
	c.size = uint32(unsafe.Sizeof(c))
	if r, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&c))); r == 0 {
		return nil, fmt.Errorf("RegisterClassEx: %w", err)
	}
	return name, nil
})

func coverDesktop(hwnd uintptr) {
	const topmost, noActivate = ^uintptr(0), 0x10
	procSetWindowPos.Call(hwnd, topmost, uintptr(metric(smXVirtualScreen)), uintptr(metric(smYVirtualScreen)),
		uintptr(metric(smCxVirtualScreen)), uintptr(metric(smCyVirtualScreen)), noActivate)
}

// Own mouse and keyboard: events without the mark of injected ones.
var privacyHooks = sync.OnceValue(func() (h struct{ key, mouse uintptr }) {
	h.key = windows.NewCallback(func(code int32, wp uintptr, e *struct{ vk, scan, flags, time uint32 }) uintptr {
		if code == 0 && e.flags&0x12 == 0 {
			return 1
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wp, uintptr(unsafe.Pointer(e)))
		return r
	})
	h.mouse = windows.NewCallback(func(code int32, wp uintptr, e *struct {
		x, y              int32
		data, flags, time uint32
	}) uintptr {
		if code == 0 && e.flags&3 == 0 {
			return 1
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wp, uintptr(unsafe.Pointer(e)))
		return r
	})
	return h
})

func startPrivacy(logf func(string, ...any)) (end func(), err error) {
	if !canPrivacy() {
		return nil, errors.New("needs Windows 10 2004 or newer")
	}
	started, done := make(chan error, 1), make(chan struct{})
	var thread uint32
	go func() {
		defer close(done)
		runtime.LockOSThread() // for good: the thread ends with its window
		thread = windows.GetCurrentThreadId()
		class, err := privacyClass()
		if err != nil {
			started <- err
			return
		}
		const (
			exTopmost, exTransparent, exTool, exLayered, exNoActivate = 0x8, 0x20, 0x80, 0x80000, 0x8000000
			popup                                                     = 0x80000000
		)
		hwnd, _, err := procCreateWindowEx.Call(exTopmost|exTransparent|exTool|exLayered|exNoActivate, uintptr(unsafe.Pointer(class)), 0, popup, 0, 0, 1, 1, 0, 0, 0, 0)
		if hwnd == 0 {
			started <- fmt.Errorf("CreateWindowEx: %w", err)
			return
		}
		defer procDestroyWindow.Call(hwnd)
		const opaque, excludeFromCapture, showNoActivate = 2, 0x11, 4
		procSetLayeredAttributes.Call(hwnd, 0, 255, opaque)
		if r, _, err := procSetDisplayAffinity.Call(hwnd, excludeFromCapture); r == 0 {
			started <- fmt.Errorf("SetWindowDisplayAffinity: %w", err)
			return
		}
		coverDesktop(hwnd)
		procShowWindow.Call(hwnd, showNoActivate)
		// The start menu and others want to be on top as well.
		procSetTimer.Call(hwnd, 1, 500, 0)
		hooks := privacyHooks()
		for id, f := range map[uintptr]uintptr{13: hooks.key, 14: hooks.mouse} {
			h, _, err := procSetWindowsHookEx.Call(id, f, 0, 0)
			if h == 0 {
				logf("host: this computer's own keyboard and mouse stay on: %v", err)
				continue
			}
			defer procUnhookWindowsHookEx.Call(h)
		}
		var m [12]uintptr // a MSG
		started <- nil
		for {
			if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	if err := <-started; err != nil {
		<-done
		return nil, err
	}
	return func() {
		const wmQuit = 0x12
		procPostThreadMessage.Call(uintptr(thread), wmQuit, 0, 0)
		<-done
	}, nil
}
