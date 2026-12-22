//go:build !windows

package host

import "context"

func inputDesktopName() string                        { return "" }
func desktopBlocked() bool                            { return false }
func watchInputDesktop(context.Context, func(string)) {}

type desktopFollower struct{}

func (*desktopFollower) sync()  {}
func (*desktopFollower) close() {}

func startCaptureProc(ctx context.Context, path string, args []string) (*captureProc, error) {
	return execCaptureProc(ctx, path, args)
}

// asUser runs a file operation with the rights of the person using the
// computer; the host already runs as that person here.
func asUser(f func(homeDir string) error) error { return f(homeDir()) }

func isService() bool          { return false }
func canSecureAttention() bool { return false }
func secureAttention() error   { return nil }
