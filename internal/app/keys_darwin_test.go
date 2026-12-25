package app

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/hajimehoshi/ebiten/v2"
)

var (
	keysMu   sync.Mutex
	keysSeen []string
)

// watchSystemKeys notes the key events that the system gives this program.
func watchSystemKeys() {
	block := objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
		keysMu.Lock()
		defer keysMu.Unlock()
		keysSeen = append(keysSeen, fmt.Sprintf("type %d key %d flags %#x", event.Send(objc.RegisterName("type")),
			uint16(event.Send(objc.RegisterName("keyCode"))), uint(event.Send(objc.RegisterName("modifierFlags")))))
		return event
	})
	ebiten.RunOnMainThread(func() {
		objc.ID(objc.GetClass("NSEvent")).Send(objc.RegisterName("addLocalMonitorForEventsMatchingMask:handler:"), 1<<10|1<<11|1<<12, block)
	})
}

func systemKeysSeen() string {
	keysMu.Lock()
	defer keysMu.Unlock()
	return "the system gave: " + strings.Join(keysSeen[max(0, len(keysSeen)-8):], "; ")
}

// checkSystemKeys looks whether the Dock has its shortcuts.
func checkSystemKeys(t *testing.T, want bool) {
	t.Helper()
	k := hotKeys()
	if k.connection == 0 || k.mode == 0 || k.isOn == 0 || k.set == 0 {
		t.Errorf("functions are missing: %+v", k)
		return
	}
	for _, key := range dockKeys {
		if is, _, _ := purego.SyscallN(k.isOn, key); (is&0xff != 0) != want {
			t.Errorf("shortcut %d of the Dock is on: %v", key, !want)
		}
	}
	if _, err := os.Stat(dockKeysOff); (err != nil) != want {
		t.Errorf("the note about them: %v", err)
	}
}
