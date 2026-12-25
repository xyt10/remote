package app

import (
	"os"
	"testing"

	"github.com/ebitengine/purego"
)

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
