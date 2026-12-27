//go:build windows || darwin || desktop

package app

import (
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"github.com/xyt10/remote/internal/stream"
)

// keyCodes are the Linux codes of the keys, which go over the wire.
var keyCodes = func() map[ebiten.Key]uint16 {
	m := map[ebiten.Key]uint16{
		ebiten.KeyEscape: 1, ebiten.KeyMinus: 12, ebiten.KeyEqual: 13, ebiten.KeyBackspace: 14, ebiten.KeyTab: 15,
		ebiten.KeyBracketLeft: 26, ebiten.KeyBracketRight: 27, ebiten.KeyEnter: 28, ebiten.KeyControlLeft: 29,
		ebiten.KeySemicolon: 39, ebiten.KeyQuote: 40, ebiten.KeyBackquote: 41, ebiten.KeyShiftLeft: 42, ebiten.KeyBackslash: 43,
		ebiten.KeyComma: 51, ebiten.KeyPeriod: 52, ebiten.KeySlash: 53, ebiten.KeyShiftRight: 54, ebiten.KeyNumpadMultiply: 55,
		ebiten.KeyAltLeft: 56, ebiten.KeySpace: 57, ebiten.KeyCapsLock: 58, ebiten.KeyNumLock: 69, ebiten.KeyScrollLock: 70,
		ebiten.KeyNumpad7: 71, ebiten.KeyNumpad8: 72, ebiten.KeyNumpad9: 73, ebiten.KeyNumpadSubtract: 74,
		ebiten.KeyNumpad4: 75, ebiten.KeyNumpad5: 76, ebiten.KeyNumpad6: 77, ebiten.KeyNumpadAdd: 78,
		ebiten.KeyNumpad1: 79, ebiten.KeyNumpad2: 80, ebiten.KeyNumpad3: 81, ebiten.KeyNumpad0: 82, ebiten.KeyNumpadDecimal: 83,
		ebiten.KeyIntlBackslash: 86, ebiten.KeyF11: 87, ebiten.KeyF12: 88, ebiten.KeyNumpadEnter: 96, ebiten.KeyControlRight: 97,
		ebiten.KeyNumpadDivide: 98, ebiten.KeyPrintScreen: 99, ebiten.KeyAltRight: 100, ebiten.KeyHome: 102, ebiten.KeyArrowUp: 103,
		ebiten.KeyPageUp: 104, ebiten.KeyArrowLeft: 105, ebiten.KeyArrowRight: 106, ebiten.KeyEnd: 107, ebiten.KeyArrowDown: 108,
		ebiten.KeyPageDown: 109, ebiten.KeyInsert: 110, ebiten.KeyDelete: 111, ebiten.KeyNumpadEqual: 117, ebiten.KeyPause: 119,
		ebiten.KeyMetaLeft: 125, ebiten.KeyMetaRight: 126, ebiten.KeyContextMenu: 127,
	}
	row := func(first uint16, keys ...ebiten.Key) {
		for i, k := range keys {
			m[k] = first + uint16(i)
		}
	}
	row(2, ebiten.KeyDigit1, ebiten.KeyDigit2, ebiten.KeyDigit3, ebiten.KeyDigit4, ebiten.KeyDigit5, ebiten.KeyDigit6, ebiten.KeyDigit7, ebiten.KeyDigit8, ebiten.KeyDigit9, ebiten.KeyDigit0)
	row(16, ebiten.KeyQ, ebiten.KeyW, ebiten.KeyE, ebiten.KeyR, ebiten.KeyT, ebiten.KeyY, ebiten.KeyU, ebiten.KeyI, ebiten.KeyO, ebiten.KeyP)
	row(30, ebiten.KeyA, ebiten.KeyS, ebiten.KeyD, ebiten.KeyF, ebiten.KeyG, ebiten.KeyH, ebiten.KeyJ, ebiten.KeyK, ebiten.KeyL)
	row(44, ebiten.KeyZ, ebiten.KeyX, ebiten.KeyC, ebiten.KeyV, ebiten.KeyB, ebiten.KeyN, ebiten.KeyM)
	row(59, ebiten.KeyF1, ebiten.KeyF2, ebiten.KeyF3, ebiten.KeyF4, ebiten.KeyF5, ebiten.KeyF6, ebiten.KeyF7, ebiten.KeyF8, ebiten.KeyF9, ebiten.KeyF10)
	row(183, ebiten.KeyF13, ebiten.KeyF14, ebiten.KeyF15, ebiten.KeyF16, ebiten.KeyF17, ebiten.KeyF18, ebiten.KeyF19, ebiten.KeyF20, ebiten.KeyF21, ebiten.KeyF22, ebiten.KeyF23, ebiten.KeyF24)
	return m
}()

// keyEvent comes from the system's keyboard hook (system_*.go).
type keyEvent struct {
	code uint16
	down bool
}

// forwarder sends the keyboard, the mouse and gamepads to the host.
type forwarder struct {
	v        *view
	rel      bool // game mouse: movements, with the pointer locked
	off      bool // only watch
	captured bool // it is locked
	settled  bool // and has moved since
	hooking  bool // keys of the system are for the host as well
	hooked   bool // for that, all keys come from the hook

	held       []uint16
	buttons    [5]bool
	x, y       float64
	sx, sy     float64 // of the wheel, not sent yet
	repeatKey  uint16
	repeatAt   time.Time
	caps       bool
	pads       [4]*stream.InputEvent
	padsUnused bool
}

func (f *forwarder) send(e stream.InputEvent) {
	if f.v.sess != nil {
		f.v.sess.Input(&e)
	}
}

// run forwards what happened in this frame. box is where the picture is;
// overBar: the mouse is on our own controls.
func (f *forwarder) run(u *ui, box rect, overBar bool) {
	modal := f.v.a.dialog != nil || u.popup != nil
	active := !f.off && ebiten.IsFocused() && f.v.sess != nil && f.v.streamed && !modal && f.v.a.cur == f.v
	if !active {
		f.release()
		return
	}
	u.wantNext = 0 // Tab is for the host
	f.hook(ebiten.IsFullscreen() || f.captured)
	now := u.now

	// Keyboard.
	if !f.hooked {
		first, then := byModifier(inpututil.AppendJustPressedKeys(nil))
		for _, c := range append(first, then...) {
			f.key(c, true, now)
		}
	}
	for len(hookedKeys) > 0 { // on a Mac only those that the window does not get
		k := <-hookedKeys
		f.key(k.code, k.down, now)
	}
	if !f.hooked {
		last, first := byModifier(inpututil.AppendJustReleasedKeys(nil))
		for _, c := range append(first, last...) {
			f.key(c, false, now)
		}
	}
	if f.v.sess == nil || f.v.a.cur != f.v { // a shortcut ended it
		return
	}
	if u.mac {
		// Caps Lock is reported as going down when it turns on and up when
		// it turns off; the host expects one press per change.
		if on := ebiten.IsCapsLockOn(); on != f.caps {
			f.caps = on
			f.tap(kCaps)
		}
	}
	if f.repeatKey != 0 && now.After(f.repeatAt) {
		f.repeatAt = now.Add(33 * time.Millisecond)
		f.send(stream.InputEvent{Type: stream.InputKey, Code: f.repeatKey, Down: true})
	}

	// Mouse.
	x, y := u.in.x, u.in.y
	if f.rel {
		if !f.captured {
			if inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft) && !overBar && box.has(x, y) {
				f.captured, f.settled = true, false
				ebiten.SetCursorMode(ebiten.CursorModeCaptured)
				f.x, f.y = ebiten.CursorPositionF()
			}
		} else {
			px, py := ebiten.CursorPositionF()
			dx, dy := math.Trunc(px-f.x), math.Trunc(py-f.y)
			if !f.settled && (dx != 0 || dy != 0) {
				// The way to the middle of the window can be part of the
				// first movement.
				f.settled, f.x, f.y = true, px, py
			} else if dx != 0 || dy != 0 {
				f.send(stream.InputEvent{Type: stream.InputMouseRel, X: int32(dx), Y: int32(dy)})
				f.x, f.y = f.x+dx, f.y+dy
			}
		}
	} else if (x != f.x || y != f.y) && !overBar && (box.has(x, y) || f.anyButton() || rect{0, 0, u.w, u.h}.has(x, y)) {
		f.x, f.y = x, y
		f.moveTo(box, x, y)
	}
	if !f.rel || f.captured {
		for b := range f.buttons {
			mb := ebiten.MouseButton(b)
			if inpututil.IsMouseButtonJustPressed(mb) && !overBar && !f.buttons[b] {
				if !f.rel {
					f.moveTo(box, x, y)
				}
				f.button(b, true)
			}
			if f.buttons[b] && !ebiten.IsMouseButtonPressed(mb) {
				f.button(b, false)
			}
		}
		if wx, wy := ebiten.Wheel(); (wx != 0 || wy != 0) && !overBar {
			f.sx -= wx * 120
			f.sy += wy * 120
			dx, dy := math.Trunc(f.sx), math.Trunc(f.sy)
			if dx != 0 || dy != 0 {
				f.send(stream.InputEvent{Type: stream.InputScroll, X: int32(dx), Y: int32(dy)})
				f.sx, f.sy = f.sx-dx, f.sy-dy
			}
		}
	}
	f.gamepads()
}

func (f *forwarder) anyButton() bool { return slices.Contains(f.buttons[:], true) }

func (f *forwarder) moveTo(box rect, x, y float64) {
	t := func(v, at, size float64) int32 { return int32(math.Round(min(max((v-at)/size, 0), 1) * 65535)) }
	f.send(stream.InputEvent{Type: stream.InputMouseAbs, X: t(x, box.x, box.w), Y: t(y, box.y, box.h)})
}

func (f *forwarder) button(b int, down bool) {
	f.buttons[b] = down
	f.send(stream.InputEvent{Type: stream.InputMouseBtn, Button: byte(b), Down: down})
}

func (f *forwarder) isHeld(codes ...uint16) bool {
	return slices.ContainsFunc(codes, func(c uint16) bool { return slices.Contains(f.held, c) })
}

func (f *forwarder) key(code uint16, down bool, now time.Time) {
	if f.v.a.u.mac && code == kCaps {
		return // followed by its state
	}
	i := slices.Index(f.held, code)
	if !down {
		if i >= 0 {
			f.held = slices.Delete(f.held, i, i+1)
			f.send(stream.InputEvent{Type: stream.InputKey, Code: code})
		}
		if f.repeatKey == code {
			f.repeatKey = 0
		}
		return
	}
	if i >= 0 {
		return
	}
	if f.isHeld(kCtrl, kRCtrl) && f.isHeld(kAlt, kRAlt) && f.isHeld(kShift, kRShift) && f.v.ownKey(code) {
		return
	}
	f.held = append(f.held, code)
	f.send(stream.InputEvent{Type: stream.InputKey, Code: code, Down: true})
	if !isModifier(code) && code != kCaps {
		f.repeatKey, f.repeatAt = code, now.Add(500*time.Millisecond)
	}
}

func isModifier(code uint16) bool {
	switch code {
	case kCtrl, kRCtrl, kAlt, kRAlt, kShift, kRShift, kMeta, kMeta + 1:
		return true
	}
	return false
}

// byModifier splits the keys of one frame. They come in the order of the
// alphabet, not of the fingers: when the computer is slow and a frame has
// Shift and A, A would be first.
func byModifier(keys []ebiten.Key) (mods, others []uint16) {
	for _, k := range keys {
		if c := keyCodes[k]; isModifier(c) {
			mods = append(mods, c)
		} else if c != 0 {
			others = append(others, c)
		}
	}
	return mods, others
}

// ownKey handles our own shortcuts: Ctrl+Alt+Shift and a letter.
func (v *view) ownKey(code uint16) bool {
	switch code {
	case kQ:
		v.a.quit(v)
	case kX:
		v.toggleFull()
	case kM:
		v.toggleMouse()
	case kS:
		v.input.release()
		v.show = !v.show
	default:
		return false
	}
	return true
}

func (f *forwarder) tap(code uint16) {
	f.send(stream.InputEvent{Type: stream.InputKey, Code: code, Down: true})
	f.send(stream.InputEvent{Type: stream.InputKey, Code: code})
}

// combo presses keys in order and releases them in reverse.
func (f *forwarder) combo(codes []uint16) {
	f.release()
	for _, c := range codes {
		f.send(stream.InputEvent{Type: stream.InputKey, Code: c, Down: true})
	}
	for i := len(codes) - 1; i >= 0; i-- {
		f.send(stream.InputEvent{Type: stream.InputKey, Code: codes[i]})
	}
}

// typeText sends text as characters, which works with any keyboard layout.
func (f *forwarder) typeText(s string) {
	for s != "" {
		n := 0
		for n < len(s) {
			_, l := utf8.DecodeRuneInString(s[n:])
			if n+l > stream.MaxInputText {
				break
			}
			n += l
		}
		f.send(stream.InputEvent{Type: stream.InputText, Text: s[:n]})
		s = s[n:]
	}
}

// release lets go of everything: keys, buttons, the pointer.
func (f *forwarder) release() {
	for _, c := range f.held {
		f.send(stream.InputEvent{Type: stream.InputKey, Code: c})
	}
	f.held, f.repeatKey = f.held[:0], 0
	for b, down := range f.buttons {
		if down {
			f.button(b, false)
		}
	}
	if f.captured {
		f.captured = false
		ebiten.SetCursorMode(ebiten.CursorModeVisible)
	}
	f.hook(false)
	for i, p := range f.pads {
		if p != nil {
			f.pads[i] = nil
			f.send(stream.InputEvent{Type: stream.InputGamepadOff, Pad: byte(i)})
		}
	}
}

func (f *forwarder) hook(on bool) {
	if on == f.hooking {
		return
	}
	f.hooking = on
	for len(hookedKeys) > 0 {
		<-hookedKeys
	}
	was := f.hooked
	if f.hooked = hookKeys(on) && on; f.hooked == was {
		return
	}
	// What is down now was seen by one side only.
	for _, c := range f.held {
		f.send(stream.InputEvent{Type: stream.InputKey, Code: c})
	}
	f.held, f.repeatKey = f.held[:0], 0
}

func (f *forwarder) gamepads() {
	n := 0
	for _, id := range ebiten.AppendGamepadIDs(nil) {
		if n == len(f.pads) || !ebiten.IsStandardGamepadLayoutAvailable(id) {
			continue
		}
		e := stream.InputEvent{Type: stream.InputGamepad, Pad: byte(n)}
		for b := ebiten.StandardGamepadButton(0); b <= ebiten.StandardGamepadButtonMax; b++ {
			if b < 17 && ebiten.IsStandardGamepadButtonPressed(id, b) {
				e.Buttons |= 1 << b
			}
		}
		axis := func(a ebiten.StandardGamepadAxis) int16 {
			v := ebiten.StandardGamepadAxisValue(id, a)
			if math.Abs(v) < .08 {
				v = 0
			}
			return int16(math.Round(min(max(v, -1), 1) * 32767))
		}
		e.LX, e.LY = axis(ebiten.StandardGamepadAxisLeftStickHorizontal), axis(ebiten.StandardGamepadAxisLeftStickVertical)
		e.RX, e.RY = axis(ebiten.StandardGamepadAxisRightStickHorizontal), axis(ebiten.StandardGamepadAxisRightStickVertical)
		trigger := func(b ebiten.StandardGamepadButton) uint8 {
			return uint8(math.Round(min(max(ebiten.StandardGamepadButtonValue(id, b), 0), 1) * 255))
		}
		e.LT, e.RT = trigger(ebiten.StandardGamepadButtonFrontBottomLeft), trigger(ebiten.StandardGamepadButtonFrontBottomRight)
		if f.pads[n] == nil || *f.pads[n] != e {
			f.pads[n] = &e
			f.send(e)
		}
		n++
	}
	for ; n < len(f.pads); n++ {
		if f.pads[n] != nil {
			f.pads[n] = nil
			f.send(stream.InputEvent{Type: stream.InputGamepadOff, Pad: byte(n)})
		}
	}
}
