//go:build darwin

package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// An autostarted program is installed as ~/Applications/Remote.app. macOS
// asks for and remembers permissions per application; a bundle gives the
// program a name there that people recognise, and says why it wants to
// record. It also does not vanish when the downloads folder is tidied up.

const appID = "io.github.xyt10.remote"

// Info.plist, also used by scripts/mac-app.sh for the download.
//
//go:embed macapp/Info.plist
var appInfo []byte

func appPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Applications", "Remote.app")
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// installApp copies exe into the bundle and returns the program to run. A
// bundle that already holds this version is left alone: signing it again
// would cost the user the permissions they granted.
func installApp(exe string) (string, error) {
	app := appPath()
	bin := filepath.Join(app, "Contents", "MacOS", "remote")
	if exe == bin {
		return bin, nil
	}
	sum, err := fileHash(exe)
	if err != nil {
		return "", err
	}
	mark := filepath.Join(app, "Contents", "Resources", "source.sha256")
	if b, err := os.ReadFile(mark); err == nil && strings.TrimSpace(string(b)) == sum {
		if _, err := os.Stat(bin); err == nil {
			return bin, nil
		}
	}
	_, statErr := os.Stat(app)
	update := statErr == nil
	// Build it next to the final place and swap: a running program must not
	// be written to.
	tmp := app + ".new"
	os.RemoveAll(tmp)
	for _, d := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(tmp, "Contents", d), 0o755); err != nil {
			return "", err
		}
	}
	defer os.RemoveAll(tmp)
	in, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(tmp, "Contents", "MacOS", "remote"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "Contents", "Info.plist"), appInfo, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "Contents", "Resources", "source.sha256"), []byte(sum+"\n"), 0o644); err != nil {
		return "", err
	}
	if msg, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", appID, tmp).CombinedOutput(); err != nil {
		return "", fmt.Errorf("codesign: %w: %s", err, strings.TrimSpace(string(msg)))
	}
	if err := os.RemoveAll(app); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, app); err != nil {
		return "", err
	}
	if update {
		// Permissions belong to the exact program that got them. Drop the
		// old entries, which would look switched on without working, so
		// macOS asks again.
		for _, s := range []string{"ScreenCapture", "Accessibility"} {
			exec.Command("/usr/bin/tccutil", "reset", s, appID).Run()
		}
		fmt.Println("程序更新了：macOS 会重新请你打开「屏幕录制」和「辅助功能」权限。")
	}
	return bin, nil
}

// removeApp deletes the bundle once neither role uses it.
func removeApp() {
	for _, role := range []string{"host", "client"} {
		if _, err := os.Stat(launchAgentPath(role)); err == nil {
			return
		}
	}
	os.RemoveAll(appPath())
}
