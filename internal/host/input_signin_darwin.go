package host

import (
	"sync"

	"github.com/xyt10/remote/internal/stream"
)

// signInInjector is for the sign-in screen, before anyone has a session.
// CGEventPost does nothing there: the pointer stays where it is and no key
// arrives. The older CGPost* calls do work (tried on macOS 15 and 26).
type signInInjector struct {
	mu      sync.Mutex
	disp    *display
	pos     cgPoint
	buttons [3]bool // left, middle, right
	held    heldTracker
	scroll  scrollAccum
}

func (s *signInInjector) setDisplay(d *display) {
	s.mu.Lock()
	s.disp = d
	s.mu.Unlock()
}

func (s *signInInjector) mouse() {
	b := func(i int) uintptr {
		if s.buttons[i] {
			return 1
		}
		return 0
	}
	cgPostMouse(s.pos, b(0), b(2), b(1))
}

func (s *signInInjector) key(code uint16, down bool) {
	if vk, ok := macKeys[code]; ok {
		cgPostKeyboardEvent(0, vk, down)
	}
}

func (s *signInInjector) Inject(e *stream.InputEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x, y, w, h := displayPoints(s.disp)
	switch e.Type {
	case stream.InputKey:
		s.held.set(e.Code, e.Down)
		s.key(e.Code, e.Down)
	case stream.InputMouseAbs:
		s.pos = cgPoint{X: x + float64(e.X)/65535*(w-1), Y: y + float64(e.Y)/65535*(h-1)}
		s.mouse()
	case stream.InputMouseRel:
		s.pos.X, s.pos.Y = clamp(s.pos.X+float64(e.X), x, x+w-1), clamp(s.pos.Y+float64(e.Y), y, y+h-1)
		s.mouse()
	case stream.InputMouseBtn:
		if int(e.Button) < len(s.buttons) {
			s.buttons[e.Button] = e.Down
			s.mouse()
		}
	case stream.InputScroll:
		if sx, sy := s.scroll.add(e.X, e.Y, 40); sx != 0 || sy != 0 {
			cgPostScroll(sy, -sx)
		}
	case stream.InputText:
		// No Unicode here, only the keys of a US keyboard.
		for _, r := range e.Text {
			code, shift, ok := usKey(r)
			if !ok {
				continue
			}
			if shift {
				s.key(42, true)
			}
			s.key(code, true)
			s.key(code, false)
			if shift {
				s.key(42, false)
			}
		}
	}
}

func (s *signInInjector) ReleaseAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for code := range s.held {
		s.key(code, false)
	}
	clear(s.held)
	if s.buttons != [3]bool{} {
		s.buttons = [3]bool{}
		s.mouse()
	}
}

func (s *signInInjector) Close() { s.ReleaseAll() }
