//go:build !windows && !darwin

package host

import "context"

// showPIN: on Linux the PIN is in the log and on the local admin page.
func showPIN(ctx context.Context, name, pin string) {}
