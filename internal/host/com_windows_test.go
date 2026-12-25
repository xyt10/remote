package host

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// What a COM method writes has to arrive, however full the stack was when it
// was called.
func TestComCallStack(t *testing.T) {
	method := windows.NewCallback(func(this uintptr, out *uintptr) uintptr { *out = 42; return 0 })
	vtbl := &[1]uintptr{method}
	obj := &struct{ vtbl *[1]uintptr }{vtbl}
	var at func(depth int) uintptr
	at = func(depth int) uintptr {
		var pad [8]byte
		if depth > 0 {
			return at(depth-1) + uintptr(pad[depth%8])
		}
		var out uintptr
		comCall(uintptr(unsafe.Pointer(obj)), 0, uintptr(unsafe.Pointer(&out)))
		return out
	}
	for depth := range 400 {
		got := make(chan uintptr)
		go func() { got <- at(depth) }() // a new, small stack every time
		if v := <-got; v != 42 {
			t.Fatalf("depth %d: got %d", depth, v)
		}
	}
}
