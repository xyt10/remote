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

// appIdentity is what macOS remembers with a permission and looks for the
// next time. Without a developer's certificate that would be the hash of
// this very build, so every update would lose the permissions, and with them
// the way to a computer that nobody sits at. The name alone lasts. It keeps
// no other program of this user from taking it, but such a program can read
// the pairing PIN and so watch the screen anyway. (Also in mac-app.sh.)
const appIdentity = `designated => identifier "` + appID + `"`

// keepsPermissions tells whether what is granted to the installed app also
// holds for the next one.
func keepsPermissions(app string) bool {
	out, _ := exec.Command("/usr/bin/codesign", "-d", "-r-", app).Output()
	for _, l := range strings.Split(string(out), "\n") {
		if strings.TrimPrefix(strings.TrimSpace(l), "# ") == appIdentity {
			return true
		}
	}
	return false
}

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
// bundle that already holds this version is left alone.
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
	asksAgain := statErr == nil && !keepsPermissions(app)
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
	if msg, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", appID, "-r="+appIdentity, tmp).CombinedOutput(); err != nil {
		return "", fmt.Errorf("codesign: %w: %s", err, strings.TrimSpace(string(msg)))
	}
	if err := os.RemoveAll(app); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, app); err != nil {
		return "", err
	}
	if asksAgain {
		// Up to 0.3.0 permissions belonged to the exact program that got
		// them. Drop the old entries, which would look switched on without
		// working, so macOS asks again.
		for _, s := range []string{"ScreenCapture", "Accessibility"} {
			exec.Command("/usr/bin/tccutil", "reset", s, appID).Run()
		}
		fmt.Println("程序更新了：macOS 会重新请你打开「屏幕录制」和「辅助功能」权限。以后再更新就不用了。")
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
