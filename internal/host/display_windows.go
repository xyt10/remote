//go:build windows

package host

import (
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
)

const defaultIsPrimary = true

var (
	dxgiDLL                = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	iidIDXGIFactory1       = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
)

// comCall calls method idx of a COM object's vtable.
//
// The directive keeps what the arguments point to on the heap: a variable on
// the stack moves when the stack grows on the way to the call, and the answer
// would be written to where it was before.
//
//go:uintptrescapes
func comCall(obj uintptr, idx int, args ...uintptr) uint32 {
	vtbl := *(*uintptr)(ptr(obj))
	fn := *(*uintptr)(ptr(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return uint32(r)
}

func comRelease(obj uintptr) { comCall(obj, 2) }

type dxgiOutputDesc struct {
	DeviceName               [32]uint16
	Left, Top, Right, Bottom int32
	Attached                 int32
	Rotation                 uint32
	Monitor                  uintptr
}

// listDisplays enumerates monitors the way ffmpeg's ddagrab does: the DXGI
// outputs of each adapter, in order.
func listDisplays() []display {
	var factory uintptr
	if r, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); r != 0 || factory == 0 {
		return nil
	}
	defer comRelease(factory)
	var out []display
	for a := 0; a < 8; a++ {
		var adapter uintptr
		if comCall(factory, 7, uintptr(a), uintptr(unsafe.Pointer(&adapter))) != 0 { // EnumAdapters
			break
		}
		for o := 0; o < 16; o++ {
			var output uintptr
			if comCall(adapter, 7, uintptr(o), uintptr(unsafe.Pointer(&output))) != 0 { // EnumOutputs
				break
			}
			var d dxgiOutputDesc
			ok := comCall(output, 7, uintptr(unsafe.Pointer(&d))) == 0 // GetDesc
			comRelease(output)
			if !ok || d.Attached == 0 {
				continue
			}
			name := strings.TrimPrefix(windows.UTF16ToString(d.DeviceName[:]), `\\.\`)
			out = append(out, display{
				Display: stream.Display{Name: name, X: int(d.Left), Y: int(d.Top), W: int(d.Right - d.Left), H: int(d.Bottom - d.Top),
					Primary: d.Left == 0 && d.Top == 0},
				index: o, adapter: a,
			})
		}
		comRelease(adapter)
	}
	return out
}
