package host

import "github.com/ebitengine/purego"

var (
	postMouseFn  func(p cgPoint, update, count, left, right, middle uintptr) int32
	postScrollFn func(count, y, x uintptr) int32
)

func registerPost(cg uintptr) {
	purego.RegisterLibFunc(&postMouseFn, cg, "CGPostMouseEvent")
	purego.RegisterLibFunc(&postScrollFn, cg, "CGPostScrollWheelEvent")
}

func cgPostMouse(p cgPoint, left, right, middle uintptr) {
	postMouseFn(p, 1, 3, left, right, middle)
}

func cgPostScroll(y, x int32) { postScrollFn(2, uintptr(y), uintptr(x)) }
