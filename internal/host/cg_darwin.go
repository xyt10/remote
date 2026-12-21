//go:build darwin

package host

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

// CoreGraphics bindings through purego: Go calls the system frameworks
// directly, so the binary needs no cgo and cross-compiles from any OS.

type cgPoint struct{ X, Y float64 }

var (
	cgOnce sync.Once
	cgErr  error

	cgEventSourceCreate             func(state int32) uintptr
	cgEventCreateKeyboardEvent      func(src uintptr, key uint16, down bool) uintptr
	cgEventCreateMouseEvent         func(src uintptr, typ uint32, pt cgPoint, button uint32) uintptr
	cgEventCreateScrollWheelEvent2  func(src uintptr, units uint32, count uint32, w1, w2, w3 int32) uintptr
	cgEventCreate                   func(src uintptr) uintptr
	cgEventGetLocation              func(ev uintptr) cgPoint
	cgEventPost                     func(tap uint32, ev uintptr)
	cgEventSetIntegerValueField     func(ev uintptr, field uint32, v int64)
	cgEventSetFlags                 func(ev uintptr, flags uint64)
	cgEventKeyboardSetUnicodeString func(ev uintptr, n uint64, s *uint16)
	cgMainDisplayID                 func() uint32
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
		purego.RegisterLibFunc(&cgEventSourceCreate, cg, "CGEventSourceCreate")
		purego.RegisterLibFunc(&cgEventCreateKeyboardEvent, cg, "CGEventCreateKeyboardEvent")
		purego.RegisterLibFunc(&cgEventCreateMouseEvent, cg, "CGEventCreateMouseEvent")
		purego.RegisterLibFunc(&cgEventCreateScrollWheelEvent2, cg, "CGEventCreateScrollWheelEvent2")
		purego.RegisterLibFunc(&cgEventCreate, cg, "CGEventCreate")
		purego.RegisterLibFunc(&cgEventGetLocation, cg, "CGEventGetLocation")
		purego.RegisterLibFunc(&cgEventPost, cg, "CGEventPost")
		purego.RegisterLibFunc(&cgEventSetIntegerValueField, cg, "CGEventSetIntegerValueField")
		purego.RegisterLibFunc(&cgEventSetFlags, cg, "CGEventSetFlags")
		purego.RegisterLibFunc(&cgEventKeyboardSetUnicodeString, cg, "CGEventKeyboardSetUnicodeString")
		purego.RegisterLibFunc(&cgMainDisplayID, cg, "CGMainDisplayID")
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
