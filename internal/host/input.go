package host

import (
	"strings"

	"github.com/xyt10/remote/internal/stream"
)

// InjectorOptions configure the platform injector.
type InjectorOptions struct {
	Logf func(string, ...any)
	// PointerRegion is what absolute pointer coordinates (0..65535) span:
	// "screen" (the captured main/primary screen, default) or "desktop"
	// (the whole virtual desktop across all monitors).
	PointerRegion string
	// SignIn: on the sign-in screen of a Mac, where nobody has a session.
	SignIn bool
}

// SystemInjector types and moves the mouse on this computer.
func SystemInjector(opts InjectorOptions) Injector { return newInjector(opts) }

// Injector turns input events from the client into OS input.
type Injector interface {
	Inject(e *stream.InputEvent)
	// ReleaseAll lifts every key/button still held (client disconnected).
	ReleaseAll()
	Close()
}

// Linux evdev codes we need by name on every platform.
const (
	btnLeft    = 0x110
	btnRight   = 0x111
	btnMiddle  = 0x112
	btnSide    = 0x113
	btnExtra   = 0x114
	keyMaxCode = 0x2ff
)

var mouseButtons = [...]uint16{btnLeft, btnMiddle, btnRight, btnSide, btnExtra}

// heldTracker remembers pressed keys so they can be released on disconnect
// (otherwise a dropped connection can leave a key stuck down on the host).
type heldTracker map[uint16]bool

func (h heldTracker) set(code uint16, down bool) {
	if down {
		h[code] = true
	} else {
		delete(h, code)
	}
}

type nopInjector struct{ logf func(string, ...any) }

func (n nopInjector) Inject(*stream.InputEvent) {}
func (n nopInjector) ReleaseAll()               {}
func (n nopInjector) Close()                    {}

// scrollAccum turns fine grained scroll deltas (120 = one notch; touchpads
// send a few units at a time) into whole steps of a given size without
// losing the remainder.
type scrollAccum struct{ x, y int32 }

func (a *scrollAccum) add(dx, dy, step int32) (int32, int32) {
	a.x += dx
	a.y += dy
	sx, sy := a.x/step, a.y/step
	a.x -= sx * step
	a.y -= sy * step
	return sx, sy
}

// usKeys are the characters on a US keyboard from each evdev code on, without
// and with Shift.
var usKeys = []struct {
	first          uint16
	plain, shifted string
}{
	{2, "1234567890-=", "!@#$%^&*()_+"},
	{16, "qwertyuiop[]", "QWERTYUIOP{}"},
	{30, "asdfghjkl;'`", "ASDFGHJKL:\"~"},
	{43, "\\zxcvbnm,./", "|ZXCVBNM<>?"},
	{57, " ", ""},
	{15, "\t", ""},
	{28, "\n", ""},
}

// usKey is the key (evdev) that types r on a US keyboard.
func usKey(r rune) (code uint16, shift, ok bool) {
	for _, k := range usKeys {
		if i := strings.IndexRune(k.plain, r); i >= 0 {
			return k.first + uint16(i), false, true
		}
		if i := strings.IndexRune(k.shifted, r); i >= 0 {
			return k.first + uint16(i), true, true
		}
	}
	return 0, false, false
}
