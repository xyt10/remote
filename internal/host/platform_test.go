package host

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// These tests run the real platform code. They matter most on the Windows
// and macOS CI runners, which have a desktop session: there a failure is a
// real failure, elsewhere missing pieces (no X server, no clipboard tool)
// only skip.

func desktopCI() bool {
	return os.Getenv("CI") != "" && (runtime.GOOS == "windows" || runtime.GOOS == "darwin")
}

func TestPlatformClipboard(t *testing.T) {
	cb := newClipboard()
	if cb == nil {
		if desktopCI() {
			t.Fatal("no clipboard")
		}
		t.Skip("no clipboard tool")
	}
	before := cb.Seq()
	want := "remote clipboard test ✓\nline 2 " + time.Now().Format(time.RFC3339Nano)
	if err := cb.Write(want); err != nil {
		if desktopCI() {
			t.Fatal(err)
		}
		t.Skipf("clipboard not usable here: %v", err)
	}
	got, err := cb.Read()
	if err != nil {
		t.Fatal(err)
	}
	if normalizeNewlines(got) != want {
		t.Fatalf("read back %q, want %q", got, want)
	}
	if after := cb.Seq(); before != 0 && after == before {
		t.Fatalf("change counter did not move (%d)", after)
	}
}

func TestPlatformDisplays(t *testing.T) {
	ds := listDisplays()
	for i, d := range ds {
		t.Logf("display %d: %+v index=%d adapter=%d pt=%v desk=%v", i+1, d.Display, d.index, d.adapter, d.pt, d.desk)
		if d.W <= 0 || d.H <= 0 {
			t.Errorf("display %d has no size", i+1)
		}
	}
	if len(ds) == 0 && desktopCI() {
		t.Fatal("no displays found")
	}
	if w, h := screenSize(); desktopCI() && (w <= 0 || h <= 0) {
		t.Fatalf("screen size %dx%d", w, h)
	}
}

// The injector must shut down promptly and ignore input afterwards.
// Nothing is injected: the runner's desktop is left alone.
func TestPlatformInjectorClose(t *testing.T) {
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	if s, ok := inj.(displaySetter); ok {
		ds := listDisplays()
		s.setDisplay(pickDisplay(ds, 0))
	}
	inj.ReleaseAll()
	done := make(chan struct{})
	go func() {
		inj.Close()
		inj.ReleaseAll()
		inj.Inject(&stream.InputEvent{Type: stream.InputScroll})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("injector blocks after Close")
	}
}
