//go:build windows

package host

import "errors"

const canLock = true

var procLockWorkStation = user32.NewProc("LockWorkStation")

// lockScreen locks the workstation (Win+L cannot be injected: Windows
// reserves it like Ctrl+Alt+Del).
func lockScreen() error {
	if r, _, err := procLockWorkStation.Call(); r == 0 {
		return errors.Join(errors.New("LockWorkStation failed"), err)
	}
	return nil
}
