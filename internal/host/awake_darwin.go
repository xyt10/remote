//go:build darwin

package host

import (
	"os"
	"os/exec"
	"strconv"
	"sync"
)

// caffeinate is part of macOS. -w ends it with the host, even if the host
// is killed.
func caffeinate(flags ...string) func() {
	cmd := exec.Command("/usr/bin/caffeinate", append(flags, "-w", strconv.Itoa(os.Getpid()))...)
	if cmd.Start() != nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	var once sync.Once
	return func() { once.Do(func() { cmd.Process.Kill(); <-done }) }
}

// keepScreenOn switches the screen on and keeps it on while streaming.
func keepScreenOn() func() {
	wake := exec.Command("/usr/bin/caffeinate", "-u", "-t", "2") // "the user is active": wakes the display
	if wake.Start() == nil {
		go wake.Wait()
	}
	return caffeinate("-d", "-i", "-m", "-s")
}

// keepReachable stops the computer from sleeping; -s only has an effect on
// mains power.
func keepReachable() func() { return caffeinate("-s") }
