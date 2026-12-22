package host

import (
	"context"
	"time"
)

// Windows shows the lock screen, the sign-in screen and administrator (UAC)
// prompts on a separate "secure" desktop. Only LocalSystem may capture it
// and type into it, so the Windows service mode (see cmd/remote) runs the
// host as LocalSystem inside the user's session. A host started by the user
// has to wait until the secure desktop is gone.
//
// The functions in desktop_windows.go follow the desktop that currently
// receives input; elsewhere there is only one.

// Notices tell the client why the picture stands still; "" means it is
// moving again.
const NoticeSecureDesktop = "secure_desktop"

// Notices about macOS permissions the user has yet to grant.
const (
	NoticeScreenPermission = "screen_permission"
	NoticeInputPermission  = "input_permission" // the picture is not affected
)

// waitForDesktop returns once the current desktop can be captured, telling
// the client if that takes a while. It returns false when ctx ends.
func waitForDesktop(ctx context.Context, notice func(string)) bool {
	if !desktopBlocked() {
		return ctx.Err() == nil
	}
	if notice != nil {
		notice(NoticeSecureDesktop)
		defer notice("")
	}
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for desktopBlocked() {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	return ctx.Err() == nil
}
