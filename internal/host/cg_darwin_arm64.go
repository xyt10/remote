package host

import "github.com/ebitengine/purego"

// These two take a variable number of arguments, which go onto the stack
// here whatever registers are free: the zeros fill up the registers.
var (
	postMouseFn  func(p cgPoint, update, count, left, _, _, _, _, _, right, middle uintptr) int32
	postScrollFn func(count, y, _, _, _, _, _, _, x uintptr) int32
)

func registerPost(cg uintptr) {
	purego.RegisterLibFunc(&postMouseFn, cg, "CGPostMouseEvent")
	purego.RegisterLibFunc(&postScrollFn, cg, "CGPostScrollWheelEvent")
}

func cgPostMouse(p cgPoint, left, right, middle uintptr) {
	postMouseFn(p, 1, 3, left, 0, 0, 0, 0, 0, right, middle)
}

func cgPostScroll(y, x int32) {
	postScrollFn(2, uintptr(y), 0, 0, 0, 0, 0, 0, uintptr(x))
}
