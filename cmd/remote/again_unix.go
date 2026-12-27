//go:build !windows

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"

	"github.com/xyt10/remote/internal/update"
)

// startAgain runs the program that has taken the place of this one, the same
// way. It returns only if that fails.
func startAgain() error {
	exe := update.Program()
	if runtime.GOOS == "darwin" {
		if strings.HasPrefix(os.Getenv("XPC_SERVICE_NAME"), "com.remote.") {
			os.Exit(0) // launchd starts it
		}
		// The window: like a double click.
		if bundle, ok := strings.CutSuffix(exe, "/Contents/MacOS/remote"); ok && len(os.Args) > 1 && (os.Args[1] == "start" || os.Args[1] == "client") {
			if err := exec.Command("/usr/bin/open", append([]string{"-n", bundle, "--args"}, os.Args[1:]...)...).Run(); err != nil {
				return err
			}
			os.Exit(0)
		}
	}
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), os.Environ())
}

func runRestartTask([]string) error { return nil }
