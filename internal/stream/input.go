package stream

import (
	"encoding/binary"
	"errors"
	"io"
)

// Input events travel on a QUIC unidirectional stream, each prefixed by a
// one byte length. Keyboard codes are Linux evdev key codes (KEY_*), the
// client maps browser key codes to them and the host maps them to the
// native platform codes.
const (
	InputKey        = 1 // code u16, down u8
	InputMouseRel   = 2 // dx i16, dy i16
	InputMouseAbs   = 3 // x u16, y u16 (0..65535 across the streamed screen)
	InputMouseBtn   = 4 // button u8 (0 left, 1 middle, 2 right, 3 back, 4 forward), down u8
	InputScroll     = 5 // dx i16, dy i16 (120 = one notch)
	InputGamepad    = 6 // index u8, buttons u32, lx ly rx ry i16, lt rt u8
	InputGamepadOff = 7 // index u8: controller disconnected
	InputText       = 8 // utf8 text (for IME / mobile keyboards)
)

// Gamepad buttons, in the W3C "standard gamepad" order.
const (
	PadA = 1 << iota
	PadB
	PadX
	PadY
	PadLB
	PadRB
	PadLTDigital
	PadRTDigital
	PadBack
	PadStart
	PadLS
	PadRS
	PadUp
	PadDown
	PadLeft
	PadRight
	PadGuide
)

// InputEvent is a decoded input event.
type InputEvent struct {
	Type    byte
	Code    uint16
	Down    bool
	X, Y    int32
	Button  byte
	Pad     byte
	Buttons uint32
	LX, LY  int16
	RX, RY  int16
	LT, RT  uint8
	Text    string
}

// ErrBadInput is returned for events that are framed correctly but cannot
// be decoded; the stream stays usable.
var ErrBadInput = errors.New("bad input event")

// ReadInput reads one event.
func ReadInput(r io.Reader) (*InputEvent, error) {
	var l [1]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	b := make([]byte, l[0])
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	e, err := ParseInput(b)
	if err != nil {
		return nil, ErrBadInput
	}
	return e, nil
}

// ParseInput decodes one event body.
func ParseInput(b []byte) (*InputEvent, error) {
	if len(b) < 1 {
		return nil, errors.New("empty input event")
	}
	e := &InputEvent{Type: b[0]}
	b = b[1:]
	need := map[byte]int{InputKey: 3, InputMouseRel: 4, InputMouseAbs: 4, InputMouseBtn: 2, InputScroll: 4, InputGamepad: 15, InputGamepadOff: 1, InputText: 0}
	n, ok := need[e.Type]
	if !ok {
		return nil, errors.New("unknown input event")
	}
	if len(b) < n {
		return nil, errors.New("short input event")
	}
	be := binary.BigEndian
	switch e.Type {
	case InputKey:
		e.Code, e.Down = be.Uint16(b), b[2] != 0
	case InputMouseRel, InputScroll:
		e.X, e.Y = int32(int16(be.Uint16(b))), int32(int16(be.Uint16(b[2:])))
	case InputMouseAbs:
		e.X, e.Y = int32(be.Uint16(b)), int32(be.Uint16(b[2:]))
	case InputMouseBtn:
		e.Button, e.Down = b[0], b[1] != 0
	case InputGamepad:
		e.Pad = b[0]
		e.Buttons = be.Uint32(b[1:])
		e.LX, e.LY = int16(be.Uint16(b[5:])), int16(be.Uint16(b[7:]))
		e.RX, e.RY = int16(be.Uint16(b[9:])), int16(be.Uint16(b[11:]))
		e.LT, e.RT = b[13], b[14]
	case InputGamepadOff:
		e.Pad = b[0]
	case InputText:
		e.Text = string(b)
	}
	return e, nil
}

// AppendInput appends an event with its length prefix, the inverse of
// ReadInput.
func AppendInput(b []byte, e *InputEvent) []byte {
	be := binary.BigEndian
	at := len(b)
	b = append(b, 0, e.Type)
	flag := func(v bool) byte {
		if v {
			return 1
		}
		return 0
	}
	switch e.Type {
	case InputKey:
		b = append(be.AppendUint16(b, e.Code), flag(e.Down))
	case InputMouseRel, InputScroll:
		b = be.AppendUint16(b, uint16(clamp16(e.X)))
		b = be.AppendUint16(b, uint16(clamp16(e.Y)))
	case InputMouseAbs:
		b = be.AppendUint16(b, uint16(min(max(e.X, 0), 65535)))
		b = be.AppendUint16(b, uint16(min(max(e.Y, 0), 65535)))
	case InputMouseBtn:
		b = append(b, e.Button, flag(e.Down))
	case InputGamepad:
		b = be.AppendUint32(append(b, e.Pad), e.Buttons)
		for _, v := range []int16{e.LX, e.LY, e.RX, e.RY} {
			b = be.AppendUint16(b, uint16(v))
		}
		b = append(b, e.LT, e.RT)
	case InputGamepadOff:
		b = append(b, e.Pad)
	case InputText:
		b = append(b, e.Text[:min(len(e.Text), MaxInputText)]...)
	}
	b[at] = byte(len(b) - at - 1)
	return b
}

// MaxInputText is the longest text in one event, in bytes.
const MaxInputText = 250

func clamp16(v int32) int16 { return int16(min(max(v, -32768), 32767)) }
