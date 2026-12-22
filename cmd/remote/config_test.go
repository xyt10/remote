package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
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

func TestIdle(t *testing.T) {
	var u pageUse
	release := make(chan bool)
	h := u.watch(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	served := make(chan bool)
	go func() { h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)); close(served) }()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	time.Sleep(20 * time.Millisecond)
	u.waitIdle(ctx, 100*time.Millisecond)
	if ctx.Err() == nil {
		t.Fatal("gave up during a request")
	}
	release <- true
	<-served
	u.waitIdle(t.Context(), 100*time.Millisecond)
	if u.active != 0 || time.Since(u.last) < 100*time.Millisecond {
		t.Error("idle too early")
	}
}
