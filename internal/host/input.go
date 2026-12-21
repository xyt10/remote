package host

import (
	"github.com/xyt10/remote/internal/stream"
)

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
