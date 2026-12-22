//go:build darwin

package host

import (
	"context"
	"os/exec"
)

// showPIN opens a dialog and returns when it is closed or ctx ends.
// The text is passed as an argument, never as script.
func showPIN(ctx context.Context, name, pin string) {
	exec.CommandContext(ctx, "/usr/bin/osascript",
		"-e", "on run argv",
		"-e", `display dialog (item 1 of argv) with title (item 2 of argv) buttons {"好"} default button 1 giving up after 120`,
		"-e", "end run",
		pinText(name, pin), pinTitle).Run()
}
