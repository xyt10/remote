package main

import (
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xyt10/remote/internal/coord"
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

// What the window saved stands in for missing arguments, but never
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

func TestJoin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	t.Setenv("HOME", dir)
	t.Setenv("REMOTE_CONTROL", "")
	t.Setenv("REMOTE_AUTHKEY", "")
	srv := httptest.NewServer(coord.NewServer("secret", "").Handler())
	defer srv.Close()
	c := &computer{nf: nodeFlags{name: "test", state: filepath.Join(dir, "client")}}
	for _, code := range []string{"", srv.URL, srv.URL + "#wrong", "http://127.0.0.1:1#secret"} {
		if err := c.Join(t.Context(), code); err == nil {
			t.Errorf("joined with %q", code)
		}
	}
	if s := c.State(t.Context()); s.Joined || s.Name == "" {
		t.Errorf("%+v", s)
	}
	if err := c.Join(t.Context(), " "+srv.URL+"/#secret\n"); err != nil {
		t.Fatal(err)
	}
	if s := c.State(t.Context()); !s.Joined || s.Control != srv.URL {
		t.Errorf("%+v", s)
	}
}
