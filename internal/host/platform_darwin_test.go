//go:build darwin

package host

import "testing"

// The purego bindings must resolve on a real Mac: a wrong symbol name only
// shows up at run time.
func TestDarwinBindings(t *testing.T) {
	if err := loadCG(); err != nil {
		t.Fatal(err)
	}
	if err := loadAppKit(); err != nil {
		t.Fatal(err)
	}
	if nsEventClass == 0 || nsPasteboardClass == 0 || selOtherEvent == 0 || selCGEvent == 0 {
		t.Fatalf("AppKit lookups failed: NSEvent=%x NSPasteboard=%x", nsEventClass, nsPasteboardClass)
	}
	if w, h := mainDisplayPoints(); w <= 0 || h <= 0 {
		t.Fatalf("main display %vx%v points", w, h)
	}
	t.Logf("accessibility trusted: %v", axIsProcessTrusted())
}
