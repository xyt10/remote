//go:build darwin

package host

import (
	"math"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/xyt10/remote/internal/stream"
)

// macOS input injection with Quartz events (CGEventPost), like Sunshine's
// macOS backend. The host process (or the terminal that starts it) needs the
// Accessibility permission: System Settings > Privacy & Security >
// Accessibility. Virtual gamepads are not possible on macOS without a
// signed DriverKit extension, so gamepad events are ignored.

const (
	cgHIDEventTap = 0

	cgLeftMouseDown     = 1
	cgLeftMouseUp       = 2
	cgRightMouseDown    = 3
	cgRightMouseUp      = 4
	cgMouseMoved        = 5
	cgLeftMouseDragged  = 6
	cgRightMouseDragged = 7
	cgOtherMouseDown    = 25
	cgOtherMouseUp      = 26
	cgOtherMouseDragged = 27
	cgFlagsChanged      = 12

	cgFieldClickState = 1
	cgFieldDeltaX     = 4
	cgFieldDeltaY     = 5

	cgScrollUnitPixel = 0

	flagCapsLock = 0x00010000
	flagShift    = 0x00020000
	flagControl  = 0x00040000
	flagOption   = 0x00080000
	flagCommand  = 0x00100000
)

// evdev key code -> macOS virtual key code (kVK_*).
var macKeys = map[uint16]uint16{
	1: 0x35, 2: 0x12, 3: 0x13, 4: 0x14, 5: 0x15, 6: 0x17, 7: 0x16, 8: 0x1A, 9: 0x1C, 10: 0x19, 11: 0x1D,
	12: 0x1B, 13: 0x18, 14: 0x33, 15: 0x30,
	16: 0x0C, 17: 0x0D, 18: 0x0E, 19: 0x0F, 20: 0x11, 21: 0x10, 22: 0x20, 23: 0x22, 24: 0x1F, 25: 0x23,
	26: 0x21, 27: 0x1E, 28: 0x24, 29: 0x3B,
	30: 0x00, 31: 0x01, 32: 0x02, 33: 0x03, 34: 0x05, 35: 0x04, 36: 0x26, 37: 0x28, 38: 0x25,
	39: 0x29, 40: 0x27, 41: 0x32, 42: 0x38, 43: 0x2A,
	44: 0x06, 45: 0x07, 46: 0x08, 47: 0x09, 48: 0x0B, 49: 0x2D, 50: 0x2E,
	51: 0x2B, 52: 0x2F, 53: 0x2C, 54: 0x3C, 55: 0x43, 56: 0x3A, 57: 0x31, 58: 0x39,
	59: 0x7A, 60: 0x78, 61: 0x63, 62: 0x76, 63: 0x60, 64: 0x61, 65: 0x62, 66: 0x64, 67: 0x65, 68: 0x6D,
	69: 0x47, // Num Lock -> keypad Clear
	71: 0x59, 72: 0x5B, 73: 0x5C, 74: 0x4E, 75: 0x56, 76: 0x57, 77: 0x58, 78: 0x45,
	79: 0x53, 80: 0x54, 81: 0x55, 82: 0x52, 83: 0x41,
	86: 0x0A, 87: 0x67, 88: 0x6F, 89: 0x5E, 96: 0x4C, 97: 0x3E, 98: 0x4B, 100: 0x3D,
	102: 0x73, 103: 0x7E, 104: 0x74, 105: 0x7B, 106: 0x7C, 107: 0x77, 108: 0x7D, 109: 0x79,
	110: 0x72, 111: 0x75, 117: 0x51, 121: 0x5F,
	122: 0x68, 123: 0x66, 124: 0x5D, 125: 0x37, 126: 0x36,
	183: 0x69, 184: 0x6B, 185: 0x71, 186: 0x6A, 187: 0x40, 188: 0x4F, 189: 0x50, 190: 0x5A,
}

// Media keys (evdev) -> NX_KEYTYPE_*: these are not key codes on macOS.
var macMediaKeys = map[uint16]int64{
	113: 7,  // mute
	114: 1,  // volume down
	115: 0,  // volume up
	163: 17, // next
	164: 16, // play/pause
	165: 18, // previous
	166: 16, // stop: macOS has none, play/pause is closest
	224: 3,  // brightness down
	225: 2,  // brightness up
}

// Modifier keys (evdev) and the event flags each one holds down: the
// modifier, and the bit that tells the left key from the right one
// (NX_DEVICE*KEYMASK). Without the latter macOS does not see the right hand
// keys go down.
var modFlags = map[uint16]uint64{
	29: flagControl | 0x1, 97: flagControl | 0x2000,
	42: flagShift | 0x2, 54: flagShift | 0x4,
	56: flagOption | 0x20, 100: flagOption | 0x40,
	125: flagCommand | 0x8, 126: flagCommand | 0x10,
}

// noSource: events are made without an event source. macOS hangs for good in
// CGEventCreate* when the source stands for the state of the hardware and
// this session does not have the screen (any more).
const noSource = 0

type macInjector struct {
	logf func(string, ...any)

	mu        sync.Mutex
	disp      *display // monitor the pointer is mapped onto (nil: main)
	held      heldTracker
	mods      map[uint16]bool
	capsOn    bool
	buttons   [5]bool
	lastClick time.Time
	lastBtn   byte
	clicks    int64
	warnPad   bool
	warnAX    time.Time
	warnMedia bool
	scroll    scrollAccum
}

func newInjector(opts InjectorOptions) Injector {
	if err := loadCG(); err != nil {
		opts.Logf("host: input disabled: %v", err)
		return nopInjector{opts.Logf}
	}
	if opts.SignIn {
		return &signInInjector{held: heldTracker{}}
	}
	m := &macInjector{logf: opts.Logf, held: heldTracker{}, mods: map[uint16]bool{}}
	m.checkAccess()
	return m
}

// checkAccess reminds the user (at most once a minute) to grant the
// Accessibility permission, without which macOS silently drops our events.
func (m *macInjector) checkAccess() {
	if axIsProcessTrusted() || time.Since(m.warnAX) < time.Minute {
		return
	}
	m.warnAX = time.Now()
	m.logf("host: macOS is blocking input: allow this program (or your terminal) in System Settings > Privacy & Security > Accessibility, then restart the host")
}

func (m *macInjector) post(ev uintptr) {
	if ev == 0 {
		return
	}
	cgEventPost(cgHIDEventTap, ev)
	cfRelease(ev)
}

func (m *macInjector) flags() uint64 {
	var f uint64
	for k := range m.mods {
		f |= modFlags[k]
	}
	if m.capsOn {
		f |= flagCapsLock
	}
	return f
}

func (m *macInjector) key(code uint16, down bool) {
	if t, ok := macMediaKeys[code]; ok {
		if err := postMediaKey(t, down); err != nil && !m.warnMedia {
			m.warnMedia = true
			m.logf("host: media keys unavailable: %v", err)
		}
		return
	}
	vk, ok := macKeys[code]
	if !ok {
		return
	}
	_, isMod := modFlags[code]
	if isMod {
		if down {
			m.mods[code] = true
		} else {
			delete(m.mods, code)
		}
	}
	if code == 58 {
		// Caps Lock is a toggle: one flags change per press.
		if !down {
			return
		}
		m.capsOn = !m.capsOn
		isMod = true
	}
	ev := cgEventCreateKeyboardEvent(noSource, vk, down)
	if ev == 0 {
		return
	}
	if isMod {
		// A real keyboard reports modifiers as flag changes, not key
		// presses; apps that watch modifiers (and Cmd+Tab) need that.
		cgEventSetType(ev, cgFlagsChanged)
	}
	cgEventSetFlags(ev, m.flags())
	m.post(ev)
}

func (m *macInjector) location() cgPoint {
	ev := cgEventCreate(0)
	if ev == 0 {
		return cgPoint{}
	}
	defer cfRelease(ev)
	return cgEventGetLocation(ev)
}

// moveType is "moved", or "dragged" while a button is held, as macOS
// applications expect.
func (m *macInjector) moveType() (uint32, uint32) {
	switch {
	case m.buttons[0]:
		return cgLeftMouseDragged, 0
	case m.buttons[2]:
		return cgRightMouseDragged, 1
	case m.buttons[1]:
		return cgOtherMouseDragged, 2
	}
	return cgMouseMoved, 0
}

func (m *macInjector) moveTo(p cgPoint, dx, dy int64) {
	typ, btn := m.moveType()
	ev := cgEventCreateMouseEvent(noSource, typ, p, btn)
	if ev == 0 {
		return
	}
	cgEventSetIntegerValueField(ev, cgFieldDeltaX, dx)
	cgEventSetIntegerValueField(ev, cgFieldDeltaY, dy)
	cgEventSetFlags(ev, m.flags())
	m.post(ev)
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func (m *macInjector) button(b byte, down bool) {
	if int(b) >= len(m.buttons) {
		return
	}
	m.buttons[b] = down
	var typ, cgBtn uint32
	switch b {
	case 0:
		typ, cgBtn = cgLeftMouseUp, 0
		if down {
			typ = cgLeftMouseDown
		}
	case 2:
		typ, cgBtn = cgRightMouseUp, 1
		if down {
			typ = cgRightMouseDown
		}
	default: // middle = 2, back = 3, forward = 4
		typ, cgBtn = cgOtherMouseUp, map[byte]uint32{1: 2, 3: 3, 4: 4}[b]
		if down {
			typ = cgOtherMouseDown
		}
	}
	if down {
		// Double clicks only work if we count them ourselves.
		if b == m.lastBtn && time.Since(m.lastClick) < 500*time.Millisecond {
			m.clicks++
		} else {
			m.clicks = 1
		}
		m.lastBtn, m.lastClick = b, time.Now()
	}
	ev := cgEventCreateMouseEvent(noSource, typ, m.location(), cgBtn)
	if ev == 0 {
		return
	}
	cgEventSetIntegerValueField(ev, cgFieldClickState, max(m.clicks, 1))
	cgEventSetFlags(ev, m.flags())
	m.post(ev)
}

func (m *macInjector) Inject(e *stream.InputEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch e.Type {
	case stream.InputKey:
		m.held.set(e.Code, e.Down)
		m.key(e.Code, e.Down)
		if e.Down {
			m.checkAccess()
		}
	case stream.InputMouseAbs:
		x, y, w, h := m.bounds()
		p := cgPoint{X: x + float64(e.X)/65535*(w-1), Y: y + float64(e.Y)/65535*(h-1)}
		m.moveTo(p, 0, 0)
	case stream.InputMouseRel:
		x, y, w, h := m.bounds()
		p := m.location()
		p.X, p.Y = clamp(p.X+float64(e.X), x, x+w-1), clamp(p.Y+float64(e.Y), y, y+h-1)
		m.moveTo(p, int64(e.X), int64(e.Y))
	case stream.InputMouseBtn:
		if int(e.Button) < len(mouseButtons) {
			m.held.set(mouseButtons[e.Button], e.Down)
		}
		m.button(e.Button, e.Down)
	case stream.InputScroll:
		// 120 units per notch on the wire; 3 units per pixel gives ~40 px
		// per wheel notch and keeps small touchpad deltas.
		sx, sy := m.scroll.add(e.X, e.Y, 3)
		if sx != 0 || sy != 0 {
			m.post(cgEventCreateScrollWheelEvent2(noSource, cgScrollUnitPixel, 2, sy, -sx, 0))
		}
	case stream.InputText:
		for _, r := range e.Text {
			u := utf16.Encode([]rune{r})
			for _, down := range []bool{true, false} {
				ev := cgEventCreateKeyboardEvent(noSource, 0, down)
				if ev == 0 {
					continue
				}
				cgEventKeyboardSetUnicodeString(ev, uint64(len(u)), &u[0])
				m.post(ev)
			}
		}
	case stream.InputGamepad:
		if !m.warnPad {
			m.warnPad = true
			m.logf("host: gamepads are not supported on macOS hosts (no virtual controller API without a DriverKit extension)")
		}
	}
}

func (m *macInjector) setDisplay(d *display) {
	m.mu.Lock()
	m.disp = d
	m.mu.Unlock()
}

// bounds is the streamed display in points. Caller holds m.mu.
func (m *macInjector) bounds() (x, y, w, h float64) {
	return displayPoints(m.disp)
}

// displayPoints is d (nil: the main display) in points.
func displayPoints(d *display) (x, y, w, h float64) {
	if d != nil && d.pt[2] > 0 {
		return d.pt[0], d.pt[1], d.pt[2], d.pt[3]
	}
	w, h = mainDisplayPoints()
	return 0, 0, w, h
}

func (m *macInjector) ReleaseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for code := range m.held {
		switch code {
		case btnLeft:
			m.button(0, false)
		case btnMiddle:
			m.button(1, false)
		case btnRight:
			m.button(2, false)
		case btnSide:
			m.button(3, false)
		case btnExtra:
			m.button(4, false)
		default:
			m.key(code, false)
		}
	}
	clear(m.held)
	clear(m.mods)
}

func (m *macInjector) Close() { m.ReleaseAll() }

// canTypeText tells whether InputText events can be injected here.
func canTypeText() bool { return true }
