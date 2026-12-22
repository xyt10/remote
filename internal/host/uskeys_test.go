package host

import "testing"

func TestUSKeys(t *testing.T) {
	for r, want := range map[rune]struct {
		code  uint16
		shift bool
	}{
		'1': {2, false}, '+': {13, true}, 'q': {16, false}, 'P': {25, true}, 'a': {30, false},
		'~': {41, true}, '\\': {43, false}, 'z': {44, false}, '?': {53, true}, ' ': {57, false},
	} {
		if code, shift, ok := usKey(r); !ok || code != want.code || shift != want.shift {
			t.Errorf("%q: %d %v %v, want %v", r, code, shift, ok, want)
		}
	}
	for r := rune(' '); r <= '~'; r++ {
		if _, _, ok := usKey(r); !ok {
			t.Errorf("no key for %q", r)
		}
	}
	if _, _, ok := usKey('é'); ok {
		t.Error("a key for é")
	}
}
