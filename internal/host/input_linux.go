//go:build linux

package host

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/xyt10/remote/internal/stream"
)

// Linux input injection through /dev/uinput: works under X11, Wayland and on
// the console, and supports gamepads, like Sunshine's inputtino backend.
// The user running the host needs write access to /dev/uinput (e.g. add a
// udev rule: KERNEL=="uinput", GROUP="input", MODE="0660").

const (
	evSyn = 0x00
	evKey = 0x01
	evRel = 0x02
	evAbs = 0x03

	relX      = 0x00
	relY      = 0x01
	relHWheel = 0x06
	relWheel  = 0x08

	absX     = 0x00
	absY     = 0x01
	absZ     = 0x02
	absRX    = 0x03
	absRY    = 0x04
	absRZ    = 0x05
	absHat0X = 0x10
	absHat0Y = 0x11

	uiSetEvBit   = 0x40045564
	uiSetKeyBit  = 0x40045565
	uiSetRelBit  = 0x40045566
	uiSetAbsBit  = 0x40045567
	uiDevCreate  = 0x5501
	uiDevDestroy = 0x5502

	busUSB     = 0x03
	busVirtual = 0x06
)

type uinputDev struct {
	f *os.File
}

type absRange struct{ code, min, max int32 }

func ioctl(fd uintptr, req, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); e != 0 {
		return e
	}
	return nil
}

func newUinput(name string, bus, vendor, product uint16, keys []uint16, rels []uint16, abs []absRange) (*uinputDev, error) {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fd := f.Fd()
	set := func(req uintptr, v uintptr) {
		if err == nil {
			err = ioctl(fd, req, v)
		}
	}
	if len(keys) > 0 {
		set(uiSetEvBit, evKey)
		for _, k := range keys {
			set(uiSetKeyBit, uintptr(k))
		}
	}
	if len(rels) > 0 {
		set(uiSetEvBit, evRel)
		for _, r := range rels {
			set(uiSetRelBit, uintptr(r))
		}
	}
	if len(abs) > 0 {
		set(uiSetEvBit, evAbs)
		for _, a := range abs {
			set(uiSetAbsBit, uintptr(a.code))
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	// struct uinput_user_dev: name[80], input_id{bustype,vendor,product,version},
	// ff_effects_max, absmax[64], absmin[64], absfuzz[64], absflat[64]
	dev := make([]byte, 80+8+4+64*4*4)
	copy(dev, name)
	le := binary.LittleEndian
	le.PutUint16(dev[80:], bus)
	le.PutUint16(dev[82:], vendor)
	le.PutUint16(dev[84:], product)
	le.PutUint16(dev[86:], 1)
	for _, a := range abs {
		le.PutUint32(dev[92+a.code*4:], uint32(a.max))
		le.PutUint32(dev[92+256+a.code*4:], uint32(a.min))
	}
	if _, err := f.Write(dev); err != nil {
		f.Close()
		return nil, err
	}
	if err := ioctl(fd, uiDevCreate, 0); err != nil {
		f.Close()
		return nil, err
	}
	return &uinputDev{f: f}, nil
}

var timevalSize = int(unsafe.Sizeof(syscall.Timeval{}))

func (d *uinputDev) emit(events ...[3]int32) {
	buf := make([]byte, 0, len(events)*(timevalSize+8)+timevalSize+8)
	add := func(typ, code, val int32) {
		buf = append(buf, make([]byte, timevalSize)...)
		buf = binary.LittleEndian.AppendUint16(buf, uint16(typ))
		buf = binary.LittleEndian.AppendUint16(buf, uint16(code))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(val))
	}
	for _, e := range events {
		add(e[0], e[1], e[2])
	}
	add(evSyn, 0, 0)
	d.f.Write(buf)
}

func (d *uinputDev) close() {
	ioctl(d.f.Fd(), uiDevDestroy, 0)
	d.f.Close()
}

type linuxInjector struct {
	logf func(string, ...any)

	mu       sync.Mutex
	kbd      *uinputDev // keyboard + relative mouse
	abs      *uinputDev // absolute pointer (like a VM "tablet")
	pads     [4]*uinputDev
	lastAbs  bool
	held     heldTracker
	btnDev   map[uint16]*uinputDev // device each held button went down on
	disp     *display              // monitor the absolute pointer is aimed at (nil: whole screen)
	warnPad  bool
	warnText bool
	scroll   scrollAccum
}

func newInjector(opts InjectorOptions) Injector {
	logf := opts.Logf
	var keys []uint16
	for k := uint16(1); k < 0x100; k++ {
		keys = append(keys, k)
	}
	keys = append(keys, mouseButtons[:]...)
	kbd, err := newUinput("Remote Keyboard/Mouse", busVirtual, 0x1209, 0x5201, keys, []uint16{relX, relY, relWheel, relHWheel}, nil)
	if err != nil {
		logf("host: input disabled: cannot use /dev/uinput (%v). Run `remote setup` once, or grant access with `sudo setfacl -m u:$USER:rw /dev/uinput`", err)
		return nopInjector{logf}
	}
	abs, err := newUinput("Remote Absolute Pointer", busVirtual, 0x1209, 0x5202, mouseButtons[:], []uint16{relWheel, relHWheel},
		[]absRange{{absX, 0, 65535}, {absY, 0, 65535}})
	if err != nil {
		logf("host: absolute pointer unavailable: %v", err)
	}
	return &linuxInjector{logf: logf, kbd: kbd, abs: abs, held: heldTracker{}, btnDev: map[uint16]*uinputDev{}}
}

func (l *linuxInjector) setDisplay(d *display) {
	l.mu.Lock()
	l.disp = d
	l.mu.Unlock()
}

// absolute maps 0..65535 over the streamed monitor onto the absolute
// device, which spans the whole X screen. Caller holds l.mu.
func (l *linuxInjector) absolute(x, y int32) (int32, int32) {
	d := l.disp
	if d == nil || d.desk.Dx() < 2 || d.desk.Dy() < 2 {
		return x, y
	}
	gx := int64(d.X) + int64(x)*int64(max(d.W-1, 0))/65535
	gy := int64(d.Y) + int64(y)*int64(max(d.H-1, 0))/65535
	return int32((gx - int64(d.desk.Min.X)) * 65535 / int64(d.desk.Dx()-1)),
		int32((gy - int64(d.desk.Min.Y)) * 65535 / int64(d.desk.Dy()-1))
}

func (l *linuxInjector) pointer() *uinputDev {
	if l.lastAbs && l.abs != nil {
		return l.abs
	}
	return l.kbd
}

func (l *linuxInjector) Inject(e *stream.InputEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch e.Type {
	case stream.InputKey:
		if e.Code == 0 || e.Code > keyMaxCode {
			return
		}
		l.held.set(e.Code, e.Down)
		l.kbd.emit([3]int32{evKey, int32(e.Code), b2i(e.Down)})
	case stream.InputMouseRel:
		l.lastAbs = false
		l.kbd.emit([3]int32{evRel, relX, e.X}, [3]int32{evRel, relY, e.Y})
	case stream.InputMouseAbs:
		if l.abs == nil {
			return
		}
		l.lastAbs = true
		x, y := l.absolute(e.X, e.Y)
		l.abs.emit([3]int32{evAbs, absX, x}, [3]int32{evAbs, absY, y})
	case stream.InputMouseBtn:
		if int(e.Button) >= len(mouseButtons) {
			return
		}
		code := mouseButtons[e.Button]
		l.held.set(code, e.Down)
		// Release on the device that saw the press, even if the pointer
		// mode changed in between, or the button stays down there.
		dev := l.pointer()
		if e.Down {
			l.btnDev[code] = dev
		} else if d := l.btnDev[code]; d != nil {
			dev = d
			delete(l.btnDev, code)
		}
		dev.emit([3]int32{evKey, int32(code), b2i(e.Down)})
	case stream.InputScroll:
		sx, sy := l.scroll.add(e.X, e.Y, 120)
		var ev [][3]int32
		if sy != 0 {
			ev = append(ev, [3]int32{evRel, relWheel, sy})
		}
		if sx != 0 {
			ev = append(ev, [3]int32{evRel, relHWheel, sx})
		}
		if len(ev) > 0 {
			l.pointer().emit(ev...)
		}
	case stream.InputGamepad:
		l.gamepad(e)
	case stream.InputGamepadOff:
		if int(e.Pad) < len(l.pads) && l.pads[e.Pad] != nil {
			l.pads[e.Pad].close()
			l.pads[e.Pad] = nil
		}
	case stream.InputText:
		if p, err := exec.LookPath("xdotool"); err == nil {
			exec.Command(p, "type", "--delay", "0", "--", e.Text).Start()
		} else if !l.warnText {
			l.warnText = true
			l.logf("host: typing text needs xdotool (e.g. sudo apt install xdotool)")
		}
	}
}

// canTypeText tells whether InputText events can be injected here.
func canTypeText() bool {
	_, err := exec.LookPath("xdotool")
	return err == nil
}

var padButtons = []struct {
	bit  uint32
	code uint16
}{
	{stream.PadA, 0x130}, {stream.PadB, 0x131}, {stream.PadX, 0x133}, {stream.PadY, 0x134},
	{stream.PadLB, 0x136}, {stream.PadRB, 0x137}, {stream.PadBack, 0x13a}, {stream.PadStart, 0x13b},
	{stream.PadGuide, 0x13c}, {stream.PadLS, 0x13d}, {stream.PadRS, 0x13e},
}

func (l *linuxInjector) gamepad(e *stream.InputEvent) {
	if int(e.Pad) >= len(l.pads) {
		return
	}
	pad := l.pads[e.Pad]
	if pad == nil {
		var keys []uint16
		for _, b := range padButtons {
			keys = append(keys, b.code)
		}
		var err error
		// Identify as an Xbox 360 pad so games pick a sane default mapping.
		pad, err = newUinput(fmt.Sprintf("Remote Gamepad %d", e.Pad+1), busUSB, 0x045e, 0x028e, keys, nil, []absRange{
			{absX, -32768, 32767}, {absY, -32768, 32767}, {absRX, -32768, 32767}, {absRY, -32768, 32767},
			{absZ, 0, 255}, {absRZ, 0, 255}, {absHat0X, -1, 1}, {absHat0Y, -1, 1},
		})
		if err != nil {
			if !l.warnPad {
				l.logf("host: gamepad unavailable: %v", err)
				l.warnPad = true
			}
			return
		}
		l.pads[e.Pad] = pad
		time.Sleep(50 * time.Millisecond) // let udev/SDL notice the device
	}
	ev := make([][3]int32, 0, 20)
	for _, b := range padButtons {
		ev = append(ev, [3]int32{evKey, int32(b.code), b2i(e.Buttons&b.bit != 0)})
	}
	hx, hy := int32(0), int32(0)
	if e.Buttons&stream.PadLeft != 0 {
		hx = -1
	} else if e.Buttons&stream.PadRight != 0 {
		hx = 1
	}
	if e.Buttons&stream.PadUp != 0 {
		hy = -1
	} else if e.Buttons&stream.PadDown != 0 {
		hy = 1
	}
	ev = append(ev,
		[3]int32{evAbs, absX, int32(e.LX)}, [3]int32{evAbs, absY, int32(e.LY)},
		[3]int32{evAbs, absRX, int32(e.RX)}, [3]int32{evAbs, absRY, int32(e.RY)},
		[3]int32{evAbs, absZ, int32(e.LT)}, [3]int32{evAbs, absRZ, int32(e.RT)},
		[3]int32{evAbs, absHat0X, hx}, [3]int32{evAbs, absHat0Y, hy},
	)
	pad.emit(ev...)
}

func (l *linuxInjector) ReleaseAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for code := range l.held {
		l.kbd.emit([3]int32{evKey, int32(code), 0})
		if l.abs != nil && code >= btnLeft && code <= btnExtra {
			l.abs.emit([3]int32{evKey, int32(code), 0})
		}
	}
	clear(l.held)
	clear(l.btnDev)
	for i, p := range l.pads {
		if p != nil {
			p.close()
			l.pads[i] = nil
		}
	}
}

func (l *linuxInjector) Close() {
	l.ReleaseAll()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kbd.close()
	if l.abs != nil {
		l.abs.close()
	}
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}
