//go:build darwin

package host

import (
	"errors"
	"os/exec"
	"strings"

	"github.com/xyt10/remote/internal/stream"
)

const canPower = true

// power puts the Mac to sleep, or has it start again or switch off the way
// the Apple menu does: programs can ask about unsaved work. The first time
// macOS asks whether this program may control System Events, on the screen
// that is being watched.
func power(action string) error {
	var cmd *exec.Cmd
	switch action {
	case stream.ActionSleep:
		cmd = exec.Command("/usr/bin/pmset", "sleepnow")
	case stream.ActionRestart:
		cmd = exec.Command("/usr/bin/osascript", "-e", `tell application "System Events" to restart`)
	case stream.ActionShutdown:
		cmd = exec.Command("/usr/bin/osascript", "-e", `tell application "System Events" to shut down`)
	default:
		return errors.New("not supported")
	}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // the question can stay open for long
	return nil
}
