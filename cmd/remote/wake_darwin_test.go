//go:build darwin

package main

import "testing"

func TestParseWomp(t *testing.T) {
	const battery = "Battery Power:\n powernap             0\n womp                 1\n sleep                1\n"
	for _, c := range []struct {
		out     string
		on, set bool
	}{
		{battery + "AC Power:\n powernap             1\n womp                 0\n", false, true},
		{battery + "AC Power:\n womp                 1\n sleep                1\n", true, true},
		{"AC Power:\n Sleep On Power Button 1\n sleep                0 (sleep prevented by caffeinate)\n", false, false},
		{battery, false, false},
	} {
		if on, set := parseWomp(c.out); on != c.on || set != c.set {
			t.Errorf("%q: %v %v", c.out, on, set)
		}
	}
}
