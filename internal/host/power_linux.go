//go:build linux

package host

import (
	"errors"
	"os/exec"
	"strings"

	"github.com/xyt10/remote/internal/stream"
)

const canPower = true

// power asks systemd.
func power(action string) error {
	verb := map[string]string{stream.ActionSleep: "suspend", stream.ActionRestart: "reboot", stream.ActionShutdown: "poweroff"}[action]
	if verb == "" {
		return errors.New("not supported")
	}
	if out, err := exec.Command("systemctl", verb).CombinedOutput(); err != nil {
		return errors.Join(err, errors.New(strings.TrimSpace(string(out))))
	}
	return nil
}
