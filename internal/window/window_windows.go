package window

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/combridge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

type (
	rect struct{ left, top, right, bottom int32 }

	wndClass struct {
		size, style        uint32
		proc               uintptr
		clsExtra, wndExtra int32
		instance           windows.Handle
		icon, cursor, bg   uintptr
		menu, name         *uint16
		smallIcon          uintptr
	}
	message struct {
		hwnd           uintptr
		message        uint32
		wParam, lParam uintptr
		time           uint32
		x, y           int32
		private        uint32
	}
	monitorInfo struct {
		size          uint32
		monitor, work rect
		flags         uint32
	}
	placement struct {
		length, flags, show uint32
		points              [4]int32
		normal              rect
		_                   [4]int32
	}
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")

	procDefWindowProc    = user32.NewProc("DefWindowProcW")
	procRegisterClass    = user32.NewProc("RegisterClassExW")
	procCreateWindow     = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetForeground    = user32.NewProc("SetForegroundWindow")
	procGetMessage       = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessage  = user32.NewProc("DispatchMessageW")
	procPostMessage      = user32.NewProc("PostMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procGetClientRect    = user32.NewProc("GetClientRect")
	procSetWindowPos     = user32.NewProc("SetWindowPos")
	procSetWindowText    = user32.NewProc("SetWindowTextW")
	procGetWindowLong    = user32.NewProc("GetWindowLongW")
	procSetWindowLong    = user32.NewProc("SetWindowLongW")
	procGetPlacement     = user32.NewProc("GetWindowPlacement")
	procSetPlacement     = user32.NewProc("SetWindowPlacement")
	procMonitorFrom      = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfo   = user32.NewProc("GetMonitorInfoW")
	procGetDpiForWindow  = user32.NewProc("GetDpiForWindow")
	procDpiContext       = user32.NewProc("SetProcessDpiAwarenessContext")
	procLoadCursor       = user32.NewProc("LoadCursorW")
	procCreateIcon       = user32.NewProc("CreateIconFromResourceEx")
	procAppID            = shell32.NewProc("SetCurrentProcessExplicitAppUserModelID")
	procGetModuleHandle  = kernel32.NewProc("GetModuleHandleW")
)

// view is the one window of this process.
type view struct {
	o          Options
	hwnd       uintptr
	controller *object
	web        *object
	full       bool
	before     placement // from before the full screen
	style      uintptr
	err        error
}

// Run shows the window until it is closed. It has to be called from the main
// goroutine, locked to the main thread.
func Run(o Options) error {
	if v, err := webviewloader.GetAvailableCoreWebView2BrowserVersionString(""); err != nil || v == "" {
		return ErrUnsupported
	}
	if err := os.MkdirAll(o.DataDir, 0o700); err != nil {
		return err
	}
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		if e, ok := err.(windows.Errno); !ok || e != 1 { // S_FALSE: already done
			return err
		}
	}
	defer windows.CoUninitialize()
	if procDpiContext.Find() == nil {
		const perMonitorV2 = ^uintptr(3) // -4
		procDpiContext.Call(perMonitorV2)
	}
	id, _ := windows.UTF16PtrFromString("io.github.xyt10.remote")
	procAppID.Call(uintptr(unsafe.Pointer(id)))

	v := &view{o: o}
	if err := v.create(); err != nil {
		return err
	}
	env := newHandler(func(hr, p uintptr) {
		if p == 0 {
			v.fail(fmt.Errorf("WebView2: %w", windows.Errno(hr)))
			return
		}
		v.fail(asObject(p).call(envCreateController, v.hwnd, newHandler(func(hr, p uintptr) {
			if p == 0 {
				v.fail(fmt.Errorf("WebView2: %w", windows.Errno(hr)))
				return
			}
			v.controller = asObject(p)
			v.controller.addRef()
			v.fail(v.setUp())
		})))
	})
	if err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(envDone(env),
		webviewloader.WithUserDataFolder(o.DataDir),
		// The sound of a stream starts without a click.
		webviewloader.WithAdditionalBrowserArguments("--autoplay-policy=no-user-gesture-required")); err != nil {
		procDestroyWindow.Call(v.hwnd)
		return fmt.Errorf("WebView2: %w", err)
	}
	if o.Close != nil {
		go func() {
			<-o.Close
			procPostMessage.Call(v.hwnd, wmClose, 0, 0)
		}()
	}
	var m message
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return v.err
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// envDone passes the loader's answer on to a handler of ours.
type envDone uintptr

func (h envDone) EnvironmentCompleted(hr webviewloader.HRESULT, env *combridge.IUnknownImpl) webviewloader.HRESULT {
	(*handler)(unsafe.Pointer(asObject(uintptr(h)))).invoke(uintptr(uint32(hr)), uintptr(unsafe.Pointer(env)))
	return 0
}

func (v *view) fail(err error) {
	if err != nil && v.err == nil {
		v.err = err
		procPostMessage.Call(v.hwnd, wmClose, 0, 0)
	}
}

// setUp makes the page a part of the window rather than a browser tab.
func (v *view) setUp() error {
	if err := v.controller.call(ctlGetWebView, uintptr(unsafe.Pointer(&v.web))); err != nil {
		return err
	}
	var s *object
	if v.web.call(viewGetSettings, uintptr(unsafe.Pointer(&s))) == nil && s != nil {
		s.call(setStatusBar, 0)
		s.call(setDevTools, 0)
		s.call(setZoom, 0)
		if s3 := s.query(&iidSettings3); s3 != nil {
			s3.call(setKeys, 0) // Ctrl+R, Ctrl+P, F5 and so on are for the remote computer
			s3.release()
		}
		s.release()
	}
	v.web.on(viewOnNavigating, func(args *object) {
		if u := args.str(navGetURI); !strings.HasPrefix(u, Local) {
			args.call(navCancel, 1)
		}
	})
	ready := false
	err := v.web.on(viewOnNavigated, func(args *object) {
		if !ready && args.int32(navSuccess) != 0 {
			ready = true
			if v.o.Ready != nil {
				v.o.Ready()
			}
		}
	})
	if err != nil {
		return err
	}
	v.web.on(viewOnPermission, func(args *object) {
		// Only our own pages are ever shown; they read the clipboard and
		// talk to this program.
		const allow = 1
		if v.o.Logf != nil {
			v.o.Logf("window: the page may use permission %d", args.int32(permGetKind))
		}
		args.call(permPut, allow)
	})
	v.web.on(viewOnNewWindow, func(args *object) {
		args.call(newPutHandled, 1)
		if u := args.str(newGetURI); v.o.OpenURL != nil && (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) {
			v.o.OpenURL(u)
		}
	})
	v.web.on(viewOnTitle, func(*object) {
		if t, err := windows.UTF16PtrFromString(v.web.str(viewGetTitle)); err == nil && *t != 0 {
			procSetWindowText.Call(v.hwnd, uintptr(unsafe.Pointer(t)))
		}
	})
	v.web.on(viewOnFull, func(*object) { v.setFull(v.web.int32(viewGetFull) != 0) })
	v.web.on(viewOnClose, func(*object) { procPostMessage.Call(v.hwnd, wmClose, 0, 0) })
	v.web.on(viewOnFailed, func(args *object) {
		const browserExited, renderExited = 0, 1
		switch args.int32(failedKind) {
		case browserExited:
			v.fail(fmt.Errorf("WebView2 has ended"))
		case renderExited:
			v.web.call(viewReload)
		}
	})
	v.resize()
	v.controller.call(ctlMoveFocus, focusProgram)
	url, err := windows.UTF16PtrFromString(v.o.URL)
	if err != nil {
		return err
	}
	return v.web.call(viewNavigate, uintptr(unsafe.Pointer(url)))
}

const (
	wmDestroy    = 0x02
	wmMove       = 0x03
	wmSize       = 0x05
	wmSetFocus   = 0x07
	wmClose      = 0x10
	wmDpiChanged = 0x2E0
	wmMoving     = 0x216

	wsOverlapped = 0x00CF0000
	wsClipKids   = 0x02000000
	gwlStyle     = ^uintptr(15) // -16
	noZOrder     = 0x04
	noActivate   = 0x10
	frameChanged = 0x20
)

var current atomic.Pointer[view]

func (v *view) create() error {
	current.Store(v)
	inst, _, _ := procGetModuleHandle.Call(0)
	const arrow, png, shared = 32512, 0x00030000, 0
	cursor, _, _ := procLoadCursor.Call(0, arrow)
	icon, _, _ := procCreateIcon.Call(uintptr(unsafe.Pointer(&iconPNG[0])), uintptr(len(iconPNG)), 1, png, 0, 0, shared)
	name, _ := windows.UTF16PtrFromString("RemoteWindow")
	wc := wndClass{proc: windows.NewCallback(wndProc), instance: windows.Handle(inst), icon: icon, smallIcon: icon, cursor: cursor, name: name}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %w", err)
	}
	title, err := windows.UTF16PtrFromString(v.o.Title)
	if err != nil {
		return err
	}
	const useDefault = 0x80000000
	hwnd, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)), wsOverlapped|wsClipKids,
		useDefault, useDefault, useDefault, useDefault, 0, 0, inst, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	v.hwnd = hwnd
	// In the middle of the screen, large but not larger than it.
	dpi := uintptr(96)
	if procGetDpiForWindow.Find() == nil {
		dpi, _, _ = procGetDpiForWindow.Call(hwnd)
	}
	mi := v.monitor()
	w, h := min(int32(1280*dpi/96), mi.work.right-mi.work.left), min(int32(820*dpi/96), mi.work.bottom-mi.work.top)
	x, y := mi.work.left+(mi.work.right-mi.work.left-w)/2, mi.work.top+(mi.work.bottom-mi.work.top-h)/2
	procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), noZOrder)
	const showNormal = 1
	// The first call of a process may use what its parent asked for (hidden).
	procShowWindow.Call(hwnd, showNormal)
	procShowWindow.Call(hwnd, showNormal)
	procSetForeground.Call(hwnd)
	return nil
}

func (v *view) monitor() monitorInfo {
	const nearest = 2
	m, _, _ := procMonitorFrom.Call(v.hwnd, nearest)
	var mi monitorInfo
	mi.size = uint32(unsafe.Sizeof(mi))
	procGetMonitorInfo.Call(m, uintptr(unsafe.Pointer(&mi)))
	return mi
}

func (v *view) resize() {
	if v.controller == nil {
		return
	}
	r := new(rect)
	procGetClientRect.Call(v.hwnd, uintptr(unsafe.Pointer(r)))
	v.controller.call(ctlPutBounds, r.args()...)
	runtime.KeepAlive(r)
}

// setFull takes the frame away and covers the screen, or puts it back.
func (v *view) setFull(on bool) {
	if on == v.full {
		return
	}
	v.full = on
	if on {
		v.before.length = uint32(unsafe.Offsetof(v.before.normal) + unsafe.Sizeof(v.before.normal))
		procGetPlacement.Call(v.hwnd, uintptr(unsafe.Pointer(&v.before)))
		v.style, _, _ = procGetWindowLong.Call(v.hwnd, gwlStyle)
		procSetWindowLong.Call(v.hwnd, gwlStyle, v.style&^wsOverlapped)
		m := v.monitor().monitor
		procSetWindowPos.Call(v.hwnd, 0, uintptr(m.left), uintptr(m.top), uintptr(m.right-m.left), uintptr(m.bottom-m.top), frameChanged)
		return
	}
	procSetWindowLong.Call(v.hwnd, gwlStyle, v.style)
	procSetPlacement.Call(v.hwnd, uintptr(unsafe.Pointer(&v.before)))
	const noSize, noMove = 1, 2
	procSetWindowPos.Call(v.hwnd, 0, 0, 0, 0, 0, noSize|noMove|noZOrder|frameChanged)
}

func wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	v := current.Load()
	switch msg {
	case wmSize:
		v.resize()
	case wmMove, wmMoving:
		if v.controller != nil {
			v.controller.call(ctlParentMoved)
		}
	case wmSetFocus:
		if v.controller != nil {
			v.controller.call(ctlMoveFocus, focusProgram)
		}
	case wmDpiChanged:
		r := **(**rect)(unsafe.Pointer(&lParam)) // where Windows wants the window now
		procSetWindowPos.Call(hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.right-r.left), uintptr(r.bottom-r.top), noZOrder|noActivate)
		return 0
	case wmClose:
		if v.controller != nil {
			v.controller.call(ctlClose)
			v.controller = nil
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wParam, lParam)
	return r
}
