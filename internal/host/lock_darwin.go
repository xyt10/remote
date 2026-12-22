//go:build darwin

package host

import "errors"

const canLock = true

// lockScreen presses Ctrl+Cmd+Q, the macOS "Lock Screen" shortcut.
func lockScreen() error {
	if err := loadCG(); err != nil {
		return err
	}
	for _, down := range []bool{true, false} {
		ev := cgEventCreateKeyboardEvent(noSource, 0x0C, down) // kVK_ANSI_Q
		if ev == 0 {
			return errors.New("cannot create key event")
		}
		cgEventSetFlags(ev, flagControl|flagCommand)
		cgEventPost(cgHIDEventTap, ev)
		cfRelease(ev)
	}
	return nil
}
