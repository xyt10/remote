//go:build windows

package host

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/xyt10/remote/internal/stream"
)

// Windows input injection with SendInput. Keys are sent as hardware scan
// codes so they work in games that read raw input. Gamepads would need the
// ViGEmBus driver and are not supported here.

var (
	user32        = syscall.NewLazyDLL("user32.dll")
	procSendInput = user32.NewProc("SendInput")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove        = 0x0001
	mouseLeftDown    = 0x0002
	mouseLeftUp      = 0x0004
	mouseRightDown   = 0x0008
	mouseRightUp     = 0x0010
	mouseMiddleDown  = 0x0020
	mouseMiddleUp    = 0x0040
	mouseXDown       = 0x0080
	mouseXUp         = 0x0100
	mouseWheel       = 0x0800
	mouseHWheel      = 0x1000
	mouseVirtualDesk = 0x4000
	mouseAbsolute    = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
	keyScancode = 0x0008
)

type mouseInput struct {
	dx, dy      int32
	mouseData   uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

type keybdInput struct {
	vk, scan    uint16
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

// The INPUT union: both variants are padded to the same size.
type mouseINPUT struct {
	typ uint32
	mi  mouseInput
}

type keyINPUT struct {
	typ uint32
	ki  keybdInput
	_   [8]byte
}

func sendMouse(m mouseInput) {
	in := mouseINPUT{typ: inputMouse, mi: m}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKey(k keybdInput) {
	in := keyINPUT{typ: inputKeyboard, ki: k}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(mouseINPUT{}))
}

// evdev code -> PC/AT set 1 scan code; codes 1..88 map one to one.
var extendedScan = map[uint16]uint16{
	96: 0x1c, 97: 0x1d, 98: 0x35, 99: 0x37, 100: 0x38, 102: 0x47, 103: 0x48, 104: 0x49,
	105: 0x4b, 106: 0x4d, 107: 0x4f, 108: 0x50, 109: 0x51, 110: 0x52, 111: 0x53,
	113: 0x20, 114: 0x2e, 115: 0x30, 125: 0x5b, 126: 0x5c, 127: 0x5d,
	163: 0x19, 164: 0x22, 165: 0x10, 166: 0x24, // media next/play/prev/stop
}

type windowsInjector struct {
	mu   sync.Mutex
	held heldTracker
}

func newInjector(logf func(string, ...any)) Injector {
	return &windowsInjector{held: heldTracker{}}
}

func (w *windowsInjector) key(code uint16, down bool) {
	var k keybdInput
	switch {
	case code == 119: // Pause has no simple scan code
		k.vk = 0x13
	case code >= 1 && code <= 88:
		k.scan, k.flags = code, keyScancode
	case code >= 183 && code <= 194: // F13..F24
		k.scan, k.flags = []uint16{0x64, 0x65, 0x66, 0x67, 0x68, 0x69, 0x6a, 0x6b, 0x6c, 0x6d, 0x6e, 0x76}[code-183], keyScancode
	default:
		sc, ok := extendedScan[code]
		if !ok {
			return
		}
		k.scan, k.flags = sc, keyScancode|keyExtended
	}
	if !down {
		k.flags |= keyUp
	}
	sendKey(k)
}

func (w *windowsInjector) Inject(e *stream.InputEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch e.Type {
	case stream.InputKey:
		w.held.set(e.Code, e.Down)
		w.key(e.Code, e.Down)
	case stream.InputMouseRel:
		sendMouse(mouseInput{dx: e.X, dy: e.Y, flags: mouseMove})
	case stream.InputMouseAbs:
		sendMouse(mouseInput{dx: e.X, dy: e.Y, flags: mouseMove | mouseAbsolute | mouseVirtualDesk})
	case stream.InputMouseBtn:
		if int(e.Button) >= len(mouseButtons) {
			return
		}
		w.held.set(mouseButtons[e.Button], e.Down)
		w.button(e.Button, e.Down)
	case stream.InputScroll:
		if e.Y != 0 {
			sendMouse(mouseInput{mouseData: uint32(e.Y), flags: mouseWheel})
		}
		if e.X != 0 {
			sendMouse(mouseInput{mouseData: uint32(e.X), flags: mouseHWheel})
		}
	case stream.InputText:
		for _, u := range syscall.StringToUTF16(e.Text) {
			if u == 0 {
				break
			}
			sendKey(keybdInput{scan: u, flags: keyUnicode})
			sendKey(keybdInput{scan: u, flags: keyUnicode | keyUp})
		}
	}
}

func (w *windowsInjector) button(b byte, down bool) {
	flags := [][2]uint32{{mouseLeftDown, mouseLeftUp}, {mouseMiddleDown, mouseMiddleUp}, {mouseRightDown, mouseRightUp}, {mouseXDown, mouseXUp}, {mouseXDown, mouseXUp}}[b]
	m := mouseInput{flags: flags[1]}
	if down {
		m.flags = flags[0]
	}
	if b == 3 {
		m.mouseData = 1
	} else if b == 4 {
		m.mouseData = 2
	}
	sendMouse(m)
}

func (w *windowsInjector) ReleaseAll() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for code := range w.held {
		switch code {
		case btnLeft:
			w.button(0, false)
		case btnMiddle:
			w.button(1, false)
		case btnRight:
			w.button(2, false)
		case btnSide:
			w.button(3, false)
		case btnExtra:
			w.button(4, false)
		default:
			w.key(code, false)
		}
	}
	clear(w.held)
}

func (w *windowsInjector) Close() { w.ReleaseAll() }
