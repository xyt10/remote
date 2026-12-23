//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// A Mac that sleeps can be woken over the network if "Wake for network
// access" is on, which is womp for pmset. One that is switched off cannot,
// Macs have no such function.

// wakeMark exists if allowWake has changed the setting.
var wakeMark = filepath.Join(loginDir, "womp-was-off")

// wompOnAC reads the setting for mains power; ok is false if this Mac does
// not have it.
func wompOnAC() (on, ok bool) {
	out, _ := exec.Command("/usr/bin/pmset", "-g", "custom").Output()
	return parseWomp(string(out))
}

func parseWomp(custom string) (on, ok bool) {
	ac := false
	for _, line := range strings.Split(custom, "\n") {
		if !strings.HasPrefix(line, " ") {
			ac = strings.HasPrefix(line, "AC Power")
			continue
		}
		if f := strings.Fields(line); ac && len(f) == 2 && f[0] == "womp" {
			return f[1] != "0", true
		}
	}
	return false, false
}

// allowWake needs root, and so does restoreWake.
func allowWake() error {
	on, ok := wompOnAC()
	switch {
	case !ok:
		return errors.New("这台 Mac 没有这项功能")
	case !on:
		if err := writeRootFile(wakeMark, nil, 0o600); err != nil {
			return err
		}
		if out, err := exec.Command("/usr/bin/pmset", "-c", "womp", "1").CombinedOutput(); err != nil {
			return fmt.Errorf("pmset: %w: %s", err, out)
		}
	}
	fmt.Println("  ✓ 远程唤醒：「唤醒以供网络访问」已打开（只能从睡眠中唤醒，Mac 关机后没法通过网络开机）")
	return nil
}

func restoreWake() {
	if _, err := os.Stat(wakeMark); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if exec.Command("/usr/bin/pmset", "-c", "womp", "0").Run() == nil {
		os.Remove(wakeMark)
	}
}
