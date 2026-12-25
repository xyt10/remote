package window

import "unsafe"

func (r *rect) args() []uintptr { w := (*[2]uintptr)(unsafe.Pointer(r)); return w[:] }
