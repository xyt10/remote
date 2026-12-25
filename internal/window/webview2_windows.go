package window

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The few calls of WebView2 that are needed, by their place in the interface
// (WebView2.idl).
const (
	envCreateController = 3 // ICoreWebView2Environment

	ctlPutBounds     = 6 // ICoreWebView2Controller
	ctlMoveFocus     = 12
	ctlParentMoved   = 23
	ctlClose         = 24
	ctlGetWebView    = 25
	focusProgram     = 0
	viewGetSettings  = 3 // ICoreWebView2
	viewNavigate     = 5
	viewOnNavigating = 7
	viewOnNavigated  = 15
	viewOnPermission = 23
	viewOnFailed     = 25
	viewReload       = 31
	viewOnNewWindow  = 44
	viewOnTitle      = 46
	viewGetTitle     = 48
	viewOnFull       = 52
	viewGetFull      = 54
	viewOnClose      = 59

	setStatusBar = 10 // ICoreWebView2Settings
	setDevTools  = 12
	setZoom      = 18
	setKeys      = 24 // ICoreWebView2Settings3, which goes on after Settings and Settings2

	permGetKind = 4 // ICoreWebView2PermissionRequestedEventArgs
	permPut     = 7

	newGetURI     = 3 // ICoreWebView2NewWindowRequestedEventArgs
	newPutHandled = 6

	navGetURI = 3 // ICoreWebView2NavigationStartingEventArgs
	navCancel = 8

	navSuccess = 3 // ICoreWebView2NavigationCompletedEventArgs

	failedKind = 3 // ICoreWebView2ProcessFailedEventArgs
)

var (
	iidUnknown   = windows.GUID{Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidSettings3 = windows.GUID{Data1: 0xfdb5ab74, Data2: 0xaf33, Data3: 0x4854, Data4: [8]byte{0x84, 0xf0, 0x0a, 0x63, 0x1d, 0xeb, 0x5e, 0xba}}
)

// object is a COM object.
type object struct{ vtbl *[64]uintptr }

// call calls the method at index n. The directive keeps what the arguments
// point to in one place: a variable on the stack can move before the call.
//
//go:uintptrescapes
func (o *object) call(n int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.vtbl[n], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(hr) < 0 {
		return syscall.Errno(hr)
	}
	return nil
}

func (o *object) query(iid *windows.GUID) *object {
	var out *object
	if o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))) != nil {
		return nil
	}
	return out
}

func (o *object) addRef()  { syscall.SyscallN(o.vtbl[1], uintptr(unsafe.Pointer(o))) }
func (o *object) release() { syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o))) }

// str reads a string the object hands over.
func (o *object) str(n int) string {
	var p *uint16
	if o.call(n, uintptr(unsafe.Pointer(&p))) != nil || p == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return windows.UTF16PtrToString(p)
}

func (o *object) int32(n int) int32 {
	var v int32
	o.call(n, uintptr(unsafe.Pointer(&v)))
	return v
}

// handler is an object of ours that WebView2 calls: every one of its event
// and completion handlers has the single method Invoke with two arguments.
type handler struct {
	vtbl   *[4]uintptr
	invoke func(a, b uintptr)
}

var (
	handlers    []*handler // kept for good
	handlerVtbl = [4]uintptr{
		windows.NewCallback(func(this *handler, iid *windows.GUID, out *uintptr) uintptr {
			const noInterface = 0x80004002
			if *iid != iidUnknown {
				*out = 0
				return noInterface
			}
			*out = uintptr(unsafe.Pointer(this))
			return 0
		}),
		windows.NewCallback(func(*handler) uintptr { return 1 }),
		windows.NewCallback(func(*handler) uintptr { return 1 }),
		windows.NewCallback(func(this *handler, a, b uintptr) uintptr { this.invoke(a, b); return 0 }),
	}
)

func newHandler(f func(a, b uintptr)) uintptr {
	h := &handler{vtbl: &handlerVtbl, invoke: f}
	handlers = append(handlers, h)
	return uintptr(unsafe.Pointer(h))
}

// on calls f for every event; n is the method that adds a handler.
func (o *object) on(n int, f func(args *object)) error {
	var token int64
	return o.call(n, newHandler(func(_, args uintptr) { f(asObject(args)) }), uintptr(unsafe.Pointer(&token)))
}

// asObject: the address comes from the system, not from Go's memory.
func asObject(p uintptr) *object { return *(**object)(unsafe.Pointer(&p)) }
