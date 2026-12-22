package main

import (
	"slices"
	"testing"
)

func TestJoinCode(t *testing.T) {
	for _, c := range []struct{ control, key, wantControl, wantKey string }{
		{"http://1.2.3.4:7470#abc", "", "http://1.2.3.4:7470", "abc"},
		{" 1.2.3.4:7470/#abc ", "old", "http://1.2.3.4:7470", "abc"},
		{"https://coord.example.com", "k", "https://coord.example.com", "k"},
		{"", "", "", ""},
	} {
		if a, k := normalizeControl(c.control, c.key); a != c.wantControl || k != c.wantKey {
			t.Errorf("%q %q -> %q %q", c.control, c.key, a, k)
		}
	}
}

// What the start page saved stands in for missing arguments, but never
// overrides a join code's own key.
func TestCompleteArgs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	t.Setenv("HOME", dir)
	t.Setenv("REMOTE_CONTROL", "")
	t.Setenv("REMOTE_AUTHKEY", "")
	if err := (joinConfig{Control: "http://saved:7470", AuthKey: "saved"}).save(); err != nil {
		t.Fatal(err)
	}
	if got, want := completeArgs("host", nil), []string{"-control", "http://saved:7470", "-authkey", "saved"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if got, want := completeArgs("host", []string{"-control=http://x:1#k"}), []string{"-control=http://x:1#k"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
