package host

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// TestEventSources tells which event sources work in the session it runs in.
// Creating an event can hang for good inside macOS, so every kind gets a
// process of its own.
func TestEventSources(t *testing.T) {
	if err := loadCG(); err != nil {
		t.Skip(err)
	}
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	var preflight func() bool
	var warp func(cgPoint) int32
	var postMouse func(p cgPoint, update, buttons, down uint32) int32
	var matching func(string) uintptr
	var getService func(port uint32, dict uintptr) uint32
	var serviceOpen func(service, task, typ uint32, conn *uint32) int32
	var hidPost func(conn, typ, loc uint32, data *[256]byte, version, flags, opts uint32) int32
	purego.RegisterLibFunc(&preflight, cg, "CGPreflightPostEventAccess")
	purego.RegisterLibFunc(&warp, cg, "CGWarpMouseCursorPosition")
	purego.RegisterLibFunc(&postMouse, cg, "CGPostMouseEvent")
	purego.RegisterLibFunc(&matching, iokit, "IOServiceMatching")
	purego.RegisterLibFunc(&getService, iokit, "IOServiceGetMatchingService")
	purego.RegisterLibFunc(&serviceOpen, iokit, "IOServiceOpen")
	purego.RegisterLibFunc(&hidPost, iokit, "IOHIDPostEvent")
	self, err := purego.Dlsym(purego.RTLD_DEFAULT, "mach_task_self_")
	if err != nil {
		t.Fatal(err)
	}
	task := **(**uint32)(unsafe.Pointer(&self))

	post := func(src uintptr, tap uint32) func(cgPoint) any {
		return func(p cgPoint) any {
			ev := cgEventCreateMouseEvent(src, cgMouseMoved, p, 0)
			cgEventPost(tap, ev)
			return ev != 0
		}
	}
	var conn uint32
	kinds := map[string]func(cgPoint) any{
		"hid-0": func(p cgPoint) any { return post(cgEventSourceCreate(1), 0)(p) },
		"none-0": post(0, 0), "none-1": post(0, 1), "none-2": post(0, 2),
		"combined-0": func(p cgPoint) any { return post(cgEventSourceCreate(0), 0)(p) },
		"combined-1": func(p cgPoint) any { return post(cgEventSourceCreate(0), 1)(p) },
		"warp":       func(p cgPoint) any { return warp(p) },
		"postmouse":  func(p cgPoint) any { return postMouse(p, 1, 1, 0) },
		"iohid": func(p cgPoint) any {
			if conn == 0 {
				if r := serviceOpen(getService(0, matching("IOHIDSystem")), task, 1, &conn); r != 0 {
					return r
				}
			}
			return hidPost(conn, 5, uint32(p.X)|uint32(p.Y)<<16, new([256]byte), 2, 0, 2)
		},
	}
	if k := os.Getenv("REMOTE_EVENT_SOURCE"); k != "" {
		m := &macInjector{}
		t.Logf("%s: trusted %v, may post %v, uid %d, pointer at %v", k, axIsProcessTrusted(), preflight(), os.Getuid(), m.location())
		for i := range 3 {
			want := cgPoint{X: 300 + 50*float64(i), Y: 400}
			r := kinds[k](want)
			time.Sleep(500 * time.Millisecond)
			t.Logf("%s: %v: wanted %v, pointer at %v", k, r, want, m.location())
		}
		return
	}
	names := slices.Sorted(maps.Keys(kinds))
	for _, k := range names {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEventSources$", "-test.v")
		cmd.Env = append(os.Environ(), "REMOTE_EVENT_SOURCE="+k)
		out, err := cmd.CombinedOutput()
		cancel()
		t.Logf("%s: %v\n%s", k, err, strings.TrimSpace(string(out)))
	}
}
