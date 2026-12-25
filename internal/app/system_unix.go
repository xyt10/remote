//go:build desktop && !windows && !darwin

package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func systemDark() bool {
	out, _ := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "color-scheme").Output()
	return strings.Contains(string(out), "dark")
}

func downloadsDir() string {
	if out, err := exec.Command("xdg-user-dir", "DOWNLOAD").Output(); err == nil && strings.HasPrefix(string(out), "/") {
		return strings.TrimSpace(string(out))
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads")
}

var hookedKeys = make(chan keyEvent)

func hookKeys(on bool) bool { return !on }

func pickFiles(title string) ([]string, error) {
	out, err := exec.Command("zenity", "--file-selection", "--multiple", "--separator=\n", "--title="+title).Output()
	if _, ok := err.(*exec.ExitError); ok {
		return nil, nil // cancelled
	}
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' }), nil
}

// onSystemQuit is for the Mac.
func onSystemQuit(func()) {}
