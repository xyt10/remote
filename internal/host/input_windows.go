//go:build windows

package host

import (
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
)

// Windows input injection with SendInput. Keys are sent as hardware scan
// codes so games that read raw input see them too. All injection happens on
// one OS thread that follows the active input desktop, so input keeps working
// on the lock screen and UAC prompts when the host runs with enough rights
// (as SYSTEM, or elevated for elevated windows). Gamepads use ViGEmBus.

var (
	user32        = windows.NewLazySystemDLL("user32.dll")
	procSendInput = user32.NewProc("SendInput")

	procGetGUIThreadInfo   = user32.NewProc("GetGUIThreadInfo")
	procSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procOpenInputDesktop   = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop   = user32.NewProc("SetThreadDesktop")
	procCloseDesktop       = user32.NewProc("CloseDesktop")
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

	smCxScreen        = 0
	smCyScreen        = 1
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCxVirtualScreen = 78
	smCyVirtualScreen = 79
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

func metric(i int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int32(r)
}

// evdev code -> PC/AT set 1 scan code; codes 1..88 map one to one.
var extendedScan = map[uint16]uint16{
	96: 0x1c, 97: 0x1d, 98: 0x35, 99: 0x37, 100: 0x38, 102: 0x47, 103: 0x48, 104: 0x49,
	105: 0x4b, 106: 0x4d, 107: 0x4f, 108: 0x50, 109: 0x51, 110: 0x52, 111: 0x53,
	113: 0x20, 114: 0x2e, 115: 0x30, 125: 0x5b, 126: 0x5c, 127: 0x5d,
	163: 0x19, 164: 0x22, 165: 0x10, 166: 0x24, // media next/play/prev/stop
}

type windowsInjector struct {
	logf   func(string, ...any)
	region string
	jobs   chan func()
	quit   chan struct{}
	once   sync.Once

	// Owned by the injection thread.
	desktop  desktopFollower
	disp     *display // monitor the pointer is mapped onto (nil: primary)
	held     heldTracker
	bus      *vigemBus
	busErr   error
	pads     [4]uint32 // ViGEm serials, 0 = not plugged
	padSince [4]time.Time
	warnPads bool
}

func newInjector(opts InjectorOptions) Injector {
	w := &windowsInjector{logf: opts.Logf, region: opts.PointerRegion, jobs: make(chan func(), 1024), quit: make(chan struct{}), held: heldTracker{}}
	go w.loop()
	return w
}

func (w *windowsInjector) loop() {
	runtime.LockOSThread() // SetThreadDesktop is per thread
	w.desktop.sync()
	defer w.desktop.close()
	for {
		select {
		case job := <-w.jobs:
			w.desktop.sync() // lock screen or UAC prompt up, or gone again?
			job()
		case <-w.quit:
			return
		}
	}
}

// do runs job on the injection thread; false once the injector is closed.
func (w *windowsInjector) do(job func()) bool {
	select {
	case w.jobs <- job:
		return true
	case <-w.quit:
		return false
	}
}

// wait runs job on the injection thread and waits for it.
func (w *windowsInjector) wait(job func()) {
	done := make(chan struct{})
	if !w.do(func() { job(); close(done) }) {
		return
	}
	select {
	case <-done:
	case <-w.quit:
	}
}

func (w *windowsInjector) send(ptr unsafe.Pointer) {
	size := unsafe.Sizeof(mouseINPUT{})
	if r, _, _ := procSendInput.Call(1, uintptr(ptr), size); r == 0 {
		// Usually ERROR_ACCESS_DENIED after the input desktop changed.
		w.desktop.last = time.Time{}
		w.desktop.sync()
		procSendInput.Call(1, uintptr(ptr), size)
	}
}

func (w *windowsInjector) sendMouse(m mouseInput) {
	in := mouseINPUT{typ: inputMouse, mi: m}
	w.send(unsafe.Pointer(&in))
}

func (w *windowsInjector) sendKey(k keybdInput) {
	in := keyINPUT{typ: inputKeyboard, ki: k}
	w.send(unsafe.Pointer(&in))
}

func (w *windowsInjector) key(code uint16, down bool) {
	var k keybdInput
	switch {
	case code == 119: // Pause has no simple scan code
		k.vk = 0x13
	case code == 69: // Num Lock: plain 0x45 is Pause to SendInput
		k.scan, k.flags = 0x45, keyScancode|keyExtended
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
	w.sendKey(k)
}

func (w *windowsInjector) setDisplay(d *display) { w.do(func() { w.disp = d }) }

// absolute maps 0..65535 over the streamed monitor to SendInput's 0..65535
// over the virtual desktop. The default capture is the primary monitor,
// whose top-left corner is (0,0) in virtual desktop coordinates.
func (w *windowsInjector) absolute(x, y int32) (int32, int32) {
	if w.region == "desktop" {
		return x, y
	}
	vx, vy := metric(smXVirtualScreen), metric(smYVirtualScreen)
	vw, vh := max(metric(smCxVirtualScreen), 2), max(metric(smCyVirtualScreen), 2)
	ox, oy := int64(0), int64(0)
	pw, ph := max(metric(smCxScreen), 1), max(metric(smCyScreen), 1)
	if d := w.disp; d != nil {
		ox, oy, pw, ph = int64(d.X), int64(d.Y), max(int32(d.W), 1), max(int32(d.H), 1)
	}
	px := ox + int64(x)*int64(pw-1)/65535
	py := oy + int64(y)*int64(ph-1)/65535
	return int32((px - int64(vx)) * 65535 / int64(vw-1)), int32((py - int64(vy)) * 65535 / int64(vh-1))
}

func (w *windowsInjector) Inject(ev *stream.InputEvent) {
	e := *ev
	w.do(func() { w.inject(&e) })
}

func (w *windowsInjector) inject(e *stream.InputEvent) {
	switch e.Type {
	case stream.InputKey:
		w.held.set(e.Code, e.Down)
		w.key(e.Code, e.Down)
	case stream.InputMouseRel:
		w.sendMouse(mouseInput{dx: e.X, dy: e.Y, flags: mouseMove})
	case stream.InputMouseAbs:
		x, y := w.absolute(e.X, e.Y)
		w.sendMouse(mouseInput{dx: x, dy: y, flags: mouseMove | mouseAbsolute | mouseVirtualDesk})
	case stream.InputMouseBtn:
		if int(e.Button) >= len(mouseButtons) {
			return
		}
		w.held.set(mouseButtons[e.Button], e.Down)
		w.button(e.Button, e.Down)
	case stream.InputScroll:
		if e.Y != 0 {
			w.sendMouse(mouseInput{mouseData: uint32(e.Y), flags: mouseWheel})
		}
		if e.X != 0 {
			w.sendMouse(mouseInput{mouseData: uint32(e.X), flags: mouseHWheel})
		}
	case stream.InputText:
		w.text(e.Text)
	case stream.InputGamepad:
		w.gamepad(e)
	case stream.InputGamepadOff:
		if int(e.Pad) < len(w.pads) && w.pads[e.Pad] != 0 {
			w.bus.unplug(w.pads[e.Pad])
			w.pads[e.Pad] = 0
		}
	}
}

// text types text into the window that has the focus.
func (w *windowsInjector) text(text string) {
	hwnd := focusedWindow()
	answers := waitForApp(hwnd, true)
	// The text box of the new Notepad reads ahead when it is busy, and finds
	// only then which characters were typed: the last one, several times.
	// This kind can be given the characters themselves.
	var class [32]uint16
	procGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
	direct := hwnd != 0 && strings.HasPrefix(strings.ToLower(windows.UTF16ToString(class[:])), "richedit")
	for _, u := range syscall.StringToUTF16(text) {
		if u == 0 {
			break
		}
		if direct {
			const wmChar = 0x102
			c := u
			if c == '\n' {
				c = '\r'
			}
			if r, _, _ := procPostMessage.Call(hwnd, wmChar, uintptr(c), 1); r != 0 {
				continue
			}
			direct = false // not allowed: it belongs to an administrator
		}
		w.sendKey(keybdInput{scan: u, flags: keyUnicode})
		w.sendKey(keybdInput{scan: u, flags: keyUnicode | keyUp})
		// Others may do the same, if for shorter.
		answers = waitForApp(hwnd, answers)
	}
}

// focusedWindow is the one that gets the keys, 0 if unknown.
func focusedWindow() uintptr {
	info := guiThreadInfo{size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	procGetGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info)))
	if info.focus == 0 {
		return info.active
	}
	return info.focus
}

// waitForApp gives the program that owns the window time to take in the last
// key, longer if it is busy. It reports whether the program answers; if not,
// there is only a pause.
func waitForApp(hwnd uintptr, answers bool) bool {
	const wmNull, abortIfHung, pause = 0, 2, 8 * time.Millisecond
	for range 3 {
		if answers && hwnd != 0 {
			var result uintptr
			r, _, _ := procSendMessageTimeout.Call(hwnd, wmNull, 0, 0, abortIfHung, 2000, uintptr(unsafe.Pointer(&result)))
			answers = r != 0
		}
		time.Sleep(pause)
	}
	return answers
}

// guiThreadInfo is GUITHREADINFO.
type guiThreadInfo struct {
	size, flags                                        uint32
	active, focus, capture, menuOwner, moveSize, caret uintptr
	caretRect                                          [4]int32
}

// padSetup is how long Windows may take to set up a new gamepad.
const padSetup = 20 * time.Second

func (w *windowsInjector) gamepad(e *stream.InputEvent) {
	if int(e.Pad) >= len(w.pads) {
		return
	}
	if w.bus == nil && w.busErr == nil {
		w.bus, w.busErr = openViGEm()
	}
	if w.busErr != nil {
		if !w.warnPads {
			w.logf("host: gamepad unavailable: %v", w.busErr)
			w.warnPads = true
		}
		return
	}
	if w.pads[e.Pad] == 0 {
		serial, err := w.bus.plug()
		if err != nil {
			if !w.warnPads {
				w.logf("host: gamepad: %v", err)
				w.warnPads = true
			}
			return
		}
		w.logf("host: virtual Xbox 360 controller %d connected", e.Pad+1)
		w.pads[e.Pad] = serial
		w.padSince[e.Pad] = time.Now()
	}
	if err := w.bus.report(w.pads[e.Pad], e); err != nil && time.Since(w.padSince[e.Pad]) > padSetup {
		// Never came up, or removed (driver restart): replug next time.
		if !w.warnPads {
			w.logf("host: gamepad: %v", err)
			w.warnPads = true
		}
		w.bus.unplug(w.pads[e.Pad])
		w.pads[e.Pad] = 0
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
	w.sendMouse(m)
}

func (w *windowsInjector) releaseAll() {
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
	for i, s := range w.pads {
		if s != 0 {
			w.bus.unplug(s)
			w.pads[i] = 0
		}
	}
}

// ReleaseAll waits until everything is released.
func (w *windowsInjector) ReleaseAll() { w.wait(w.releaseAll) }

func (w *windowsInjector) Close() {
	w.wait(func() {
		w.releaseAll()
		if w.bus != nil {
			w.bus.close()
			w.bus = nil
		}
	})
	w.once.Do(func() { close(w.quit) })
}

// canTypeText tells whether InputText events can be injected here.
func canTypeText() bool { return true }
