//go:build linux

package host

import (
	"errors"
	"os/exec"
)

const canLock = true

// lockScreen asks logind, then the desktop's screen saver, to lock.
func lockScreen() error {
	var errs []error
	for _, c := range [][]string{{"loginctl", "lock-sessions"}, {"xdg-screensaver", "lock"}} {
		err := exec.Command(c[0], c[1:]...).Run()
		if err == nil {
			return nil
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
