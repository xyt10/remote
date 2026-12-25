package window

import "unsafe"

func (r *rect) args() []uintptr { w := (*[4]uintptr)(unsafe.Pointer(r)); return w[:] }
