//go:build windows

package host

import (
	"encoding/binary"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
)

// Virtual Xbox 360 controllers through the ViGEmBus driver
// (https://github.com/nefarius/ViGEmBus, the driver Sunshine uses). We talk
// to the bus directly with DeviceIoControl, so no ViGEmClient.dll is needed;
// only the driver has to be installed. Layouts follow ViGEm/km/BusShared.h.

var vigemBusGUID = windows.GUID{Data1: 0x96E42B22, Data2: 0xF5E9, Data3: 0x42F8, Data4: [8]byte{0xB0, 0x43, 0xED, 0x0F, 0x93, 0x2F, 0x01, 0x4F}}

// CTL_CODE(FILE_DEVICE_BUS_EXTENDER, 0x801+n, METHOD_BUFFERED, FILE_WRITE_DATA)
func vigemIOCTL(fn uint32) uint32 { return 0x2A<<16 | 2<<14 | (0x801+fn)<<2 }

var (
	ioctlPlugin      = vigemIOCTL(0x000)
	ioctlUnplug      = vigemIOCTL(0x001)
	ioctlCheckVer    = vigemIOCTL(0x002)
	ioctlWaitReady   = vigemIOCTL(0x003)
	ioctlXUSBReport  = vigemIOCTL(0x201)
	vigemVersion     = uint32(1)
	targetXbox360    = uint32(0)
	xboxVendor       = uint16(0x045E)
	xboxProduct      = uint16(0x028E)
	errViGEmNotFound = errors.New("ViGEmBus driver not installed: run `remote setup` on this computer")
)

type vigemBus struct {
	h windows.Handle
}

func openViGEm() (*vigemBus, error) {
	paths, err := windows.CM_Get_Device_Interface_List("", &vigemBusGUID, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if err != nil || len(paths) == 0 {
		return nil, errViGEmNotFound
	}
	var lastErr error = errViGEmNotFound
	for _, p := range paths {
		if p == "" {
			continue
		}
		name, err := windows.UTF16PtrFromString(p)
		if err != nil {
			continue
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			lastErr = fmt.Errorf("open ViGEmBus: %w", err)
			continue
		}
		b := &vigemBus{h: h}
		if err := b.ioctl(ioctlCheckVer, le32(8, vigemVersion)); err != nil {
			windows.CloseHandle(h)
			lastErr = fmt.Errorf("ViGEmBus version mismatch: %w", err)
			continue
		}
		return b, nil
	}
	return nil, lastErr
}

// GamepadDriverInstalled reports whether ViGEmBus is installed and usable.
func GamepadDriverInstalled() bool {
	b, err := openViGEm()
	if err != nil {
		return false
	}
	b.close()
	return true
}

func le32(vals ...uint32) []byte {
	b := make([]byte, 0, 4*len(vals))
	for _, v := range vals {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}

func (b *vigemBus) ioctl(code uint32, in []byte) error {
	var n uint32
	return windows.DeviceIoControl(b.h, code, &in[0], uint32(len(in)), nil, 0, &n, nil)
}

// plug adds a virtual Xbox 360 pad and returns its serial number.
func (b *vigemBus) plug() (uint32, error) {
	var lastErr error
	for serial := uint32(1); serial <= 16; serial++ {
		// VIGEM_PLUGIN_TARGET: Size, SerialNo, TargetType, VendorId(u16), ProductId(u16)
		in := le32(16, serial, targetXbox360)
		in = binary.LittleEndian.AppendUint16(in, xboxVendor)
		in = binary.LittleEndian.AppendUint16(in, xboxProduct)
		if err := b.ioctl(ioctlPlugin, in); err != nil {
			lastErr = err // serial in use by another application: try the next
			continue
		}
		// Drivers >= 1.17 tell us when the pad accepts reports; older ones
		// reject this request, which is fine.
		if err := b.ioctl(ioctlWaitReady, le32(8, serial)); err != nil && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			b.unplug(serial)
			return 0, err
		}
		return serial, nil
	}
	return 0, fmt.Errorf("ViGEmBus plugin failed: %v", lastErr)
}

func (b *vigemBus) unplug(serial uint32) { b.ioctl(ioctlUnplug, le32(8, serial)) }

// XUSB_REPORT button bits.
var xusbButtons = []struct{ wire, xusb uint32 }{
	{stream.PadUp, 0x0001}, {stream.PadDown, 0x0002}, {stream.PadLeft, 0x0004}, {stream.PadRight, 0x0008},
	{stream.PadStart, 0x0010}, {stream.PadBack, 0x0020}, {stream.PadLS, 0x0040}, {stream.PadRS, 0x0080},
	{stream.PadLB, 0x0100}, {stream.PadRB, 0x0200}, {stream.PadGuide, 0x0400},
	{stream.PadA, 0x1000}, {stream.PadB, 0x2000}, {stream.PadX, 0x4000}, {stream.PadY, 0x8000},
}

// flipAxis converts our "down is positive" Y axis to XInput's "up is positive".
func flipAxis(v int16) int16 {
	if v == -32768 {
		return 32767
	}
	return -v
}

func (b *vigemBus) report(serial uint32, e *stream.InputEvent) error {
	var buttons uint16
	for _, m := range xusbButtons {
		if e.Buttons&m.wire != 0 {
			buttons |= uint16(m.xusb)
		}
	}
	// XUSB_SUBMIT_REPORT: Size, SerialNo, XUSB_REPORT{wButtons, bLeftTrigger,
	// bRightTrigger, sThumbLX, sThumbLY, sThumbRX, sThumbRY}
	in := le32(20, serial)
	in = binary.LittleEndian.AppendUint16(in, buttons)
	in = append(in, e.LT, e.RT)
	for _, v := range []int16{e.LX, flipAxis(e.LY), e.RX, flipAxis(e.RY)} {
		in = binary.LittleEndian.AppendUint16(in, uint16(v))
	}
	return b.ioctl(ioctlXUSBReport, in)
}

func (b *vigemBus) close() { windows.CloseHandle(b.h) }
