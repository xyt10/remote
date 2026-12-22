package host

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestEventSources tells which event sources work in the session it runs in.
// Creating an event can hang for good inside macOS, so every kind gets a
// process of its own.
func TestEventSources(t *testing.T) {
	if err := loadCG(); err != nil {
		t.Skip(err)
	}
	kinds := map[string]func() uintptr{
		"none":     func() uintptr { return 0 },
		"private":  func() uintptr { return cgEventSourceCreate(-1) },
		"combined": func() uintptr { return cgEventSourceCreate(0) },
		"hid":      func() uintptr { return cgEventSourceCreate(1) },
	}
	if k := os.Getenv("REMOTE_EVENT_SOURCE"); k != "" {
		src := kinds[k]()
		m := &macInjector{logf: t.Logf, src: src, held: heldTracker{}, mods: map[uint16]bool{}}
		for i := range 4 {
			want := cgPoint{X: 300 + 10*float64(i), Y: 400}
			m.moveTo(want, 0, 0)
			time.Sleep(700 * time.Millisecond)
			t.Logf("%s: source %#x, move %d done, wanted %v, pointer at %v", k, src, i, want, m.location())
		}
		ev := cgEventCreateKeyboardEvent(src, 0x3F, true) // Fn, not posted
		t.Logf("%s: key event %v", k, ev != 0)
		return
	}
	for k := range kinds {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEventSources$", "-test.v")
		cmd.Env = append(os.Environ(), "REMOTE_EVENT_SOURCE="+k)
		out, err := cmd.CombinedOutput()
		cancel()
		t.Logf("%s: %v\n%s", k, err, strings.TrimSpace(string(out)))
	}
}
