package window

import "unsafe"

// A RECT as an argument: by its address on x64, in registers on ARM, on the
// stack on x86.
func (r *rect) args() []uintptr { return []uintptr{uintptr(unsafe.Pointer(r))} }
