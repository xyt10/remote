//go:build darwin

package host

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// CoreGraphics bindings through purego: Go calls the system frameworks
// directly, so the binary needs no cgo and cross-compiles from any OS.

type cgPoint struct{ X, Y float64 }
type cgSize struct{ W, H float64 }
type cgRect struct {
	Origin cgPoint
	Size   cgSize
}

var (
	cgOnce sync.Once
	cgErr  error

	cgEventCreateKeyboardEvent      func(src uintptr, key uint16, down bool) uintptr
	cgEventCreateMouseEvent         func(src uintptr, typ uint32, pt cgPoint, button uint32) uintptr
	cgEventCreateScrollWheelEvent2  func(src uintptr, units uint32, count uint32, w1, w2, w3 int32) uintptr
	cgEventCreate                   func(src uintptr) uintptr
	cgEventGetLocation              func(ev uintptr) cgPoint
	cgEventPost                     func(tap uint32, ev uintptr)
	cgPostKeyboardEvent             func(char, key uint16, down bool) int32
	cgEventSetIntegerValueField     func(ev uintptr, field uint32, v int64)
	cgEventSetFlags                 func(ev uintptr, flags uint64)
	cgEventSetType                  func(ev uintptr, typ uint32)
	cgEventKeyboardSetUnicodeString func(ev uintptr, n uint64, s *uint16)
	cgMainDisplayID                 func() uint32
	cgGetActiveDisplayList          func(max uint32, ids *uint32, count *uint32) int32
	cgDisplayBounds                 func(id uint32) cgRect
	cgDisplayPixelsWide             func(id uint32) uint64
	cgDisplayPixelsHigh             func(id uint32) uint64
	cgDisplayCopyDisplayMode        func(id uint32) uintptr
	cgDisplayModeGetWidth           func(mode uintptr) uint64
	cgDisplayModeGetHeight          func(mode uintptr) uint64
	cgDisplayModeGetPixelWidth      func(mode uintptr) uint64
	cgDisplayModeGetPixelHeight     func(mode uintptr) uint64
	cgDisplayModeRelease            func(mode uintptr)
	cfRelease                       func(ref uintptr)
	axIsProcessTrusted              func() bool
)

func loadCG() error {
	cgOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				cgErr = fmt.Errorf("CoreGraphics: %v", r)
			}
		}()
		const rtld = purego.RTLD_NOW | purego.RTLD_GLOBAL
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", rtld)
		if err != nil {
			cgErr = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", rtld)
		if err != nil {
			cgErr = err
			return
		}
		as, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", rtld)
		if err != nil {
			cgErr = err
			return
		}
		purego.RegisterLibFunc(&cgPostKeyboardEvent, cg, "CGPostKeyboardEvent")
		registerPost(cg)
		purego.RegisterLibFunc(&cgEventCreateKeyboardEvent, cg, "CGEventCreateKeyboardEvent")
		purego.RegisterLibFunc(&cgEventCreateMouseEvent, cg, "CGEventCreateMouseEvent")
		purego.RegisterLibFunc(&cgEventCreateScrollWheelEvent2, cg, "CGEventCreateScrollWheelEvent2")
		purego.RegisterLibFunc(&cgEventCreate, cg, "CGEventCreate")
		purego.RegisterLibFunc(&cgEventGetLocation, cg, "CGEventGetLocation")
		purego.RegisterLibFunc(&cgEventPost, cg, "CGEventPost")
		purego.RegisterLibFunc(&cgEventSetIntegerValueField, cg, "CGEventSetIntegerValueField")
		purego.RegisterLibFunc(&cgEventSetFlags, cg, "CGEventSetFlags")
		purego.RegisterLibFunc(&cgEventSetType, cg, "CGEventSetType")
		purego.RegisterLibFunc(&cgEventKeyboardSetUnicodeString, cg, "CGEventKeyboardSetUnicodeString")
		purego.RegisterLibFunc(&cgMainDisplayID, cg, "CGMainDisplayID")
		purego.RegisterLibFunc(&cgGetActiveDisplayList, cg, "CGGetActiveDisplayList")
		purego.RegisterLibFunc(&cgDisplayBounds, cg, "CGDisplayBounds")
		purego.RegisterLibFunc(&cgDisplayPixelsWide, cg, "CGDisplayPixelsWide")
		purego.RegisterLibFunc(&cgDisplayPixelsHigh, cg, "CGDisplayPixelsHigh")
		purego.RegisterLibFunc(&cgDisplayCopyDisplayMode, cg, "CGDisplayCopyDisplayMode")
		purego.RegisterLibFunc(&cgDisplayModeGetWidth, cg, "CGDisplayModeGetWidth")
		purego.RegisterLibFunc(&cgDisplayModeGetHeight, cg, "CGDisplayModeGetHeight")
		purego.RegisterLibFunc(&cgDisplayModeGetPixelWidth, cg, "CGDisplayModeGetPixelWidth")
		purego.RegisterLibFunc(&cgDisplayModeGetPixelHeight, cg, "CGDisplayModeGetPixelHeight")
		purego.RegisterLibFunc(&cgDisplayModeRelease, cg, "CGDisplayModeRelease")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&axIsProcessTrusted, as, "AXIsProcessTrusted")
	})
	return cgErr
}

// mainDisplayPoints returns the main display size in points (the unit of
// event coordinates; on Retina screens half the pixel size).
func mainDisplayPoints() (float64, float64) {
	mode := cgDisplayCopyDisplayMode(cgMainDisplayID())
	if mode == 0 {
		return float64(cgDisplayPixelsWide(cgMainDisplayID())), float64(cgDisplayPixelsHigh(cgMainDisplayID()))
	}
	defer cgDisplayModeRelease(mode)
	return float64(cgDisplayModeGetWidth(mode)), float64(cgDisplayModeGetHeight(mode))
}

// AppKit, for media keys (macOS handles volume, brightness and play/pause
// as NSSystemDefined events, not as key codes) and the clipboard's change
// counter.
var (
	akOnce sync.Once
	akErr  error

	objcGetClass      func(name string) uintptr
	selRegisterName   func(name string) uintptr
	autoreleasePush   func() uintptr
	autoreleasePop    func(pool uintptr)
	msgSendOtherEvent func(cls, sel uintptr, typ uint64, loc cgPoint, flags uint64, ts float64, win int64, ctx uintptr, subtype int16, d1, d2 int64) uintptr
	msgSendPtr        func(obj, sel uintptr) uintptr
	nsEventClass      uintptr
	selOtherEvent     uintptr
	selCGEvent        uintptr
	nsPasteboardClass uintptr
	selGeneralPB      uintptr
	selChangeCount    uintptr
)

func loadAppKit() error {
	akOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				akErr = fmt.Errorf("AppKit: %v", r)
			}
		}()
		const rtld = purego.RTLD_NOW | purego.RTLD_GLOBAL
		objc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", rtld)
		if err != nil {
			akErr = err
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", rtld); err != nil {
			akErr = err
			return
		}
		purego.RegisterLibFunc(&objcGetClass, objc, "objc_getClass")
		purego.RegisterLibFunc(&selRegisterName, objc, "sel_registerName")
		purego.RegisterLibFunc(&autoreleasePush, objc, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&autoreleasePop, objc, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&msgSendOtherEvent, objc, "objc_msgSend")
		purego.RegisterLibFunc(&msgSendPtr, objc, "objc_msgSend")
		nsEventClass = objcGetClass("NSEvent")
		selOtherEvent = selRegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:")
		selCGEvent = selRegisterName("CGEvent")
		nsPasteboardClass = objcGetClass("NSPasteboard")
		selGeneralPB = selRegisterName("generalPasteboard")
		selChangeCount = selRegisterName("changeCount")
		if nsEventClass == 0 {
			akErr = fmt.Errorf("AppKit: NSEvent not found")
		}
	})
	return akErr
}

// postMediaKey posts a media key press or release (NX_KEYTYPE_* in keyType),
// the way the keyboard's own media keys arrive.
func postMediaKey(keyType int64, down bool) error {
	if err := loadAppKit(); err != nil {
		return err
	}
	const nsSystemDefined = 14
	const subtypeAuxControlButtons = 8
	state := int64(0xb)
	if down {
		state = 0xa
	}
	runtime.LockOSThread() // a pool belongs to its thread
	defer runtime.UnlockOSThread()
	pool := autoreleasePush()
	defer autoreleasePop(pool)
	ev := msgSendOtherEvent(nsEventClass, selOtherEvent, nsSystemDefined, cgPoint{}, uint64(state<<8), 0, 0, 0,
		subtypeAuxControlButtons, keyType<<16|state<<8, -1)
	if ev == 0 {
		return fmt.Errorf("NSEvent: cannot create media key event")
	}
	cg := msgSendPtr(ev, selCGEvent) // owned by the autoreleased NSEvent
	if cg == 0 {
		return fmt.Errorf("NSEvent: no CGEvent")
	}
	cgEventPost(0, cg)
	return nil
}

// ptrTo turns the address of a variable that holds an address from the
// system into a pointer to a Go pointer.
func ptrTo(p *uintptr) unsafe.Pointer { return unsafe.Pointer(p) }
