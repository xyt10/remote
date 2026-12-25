package window

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "Downloads")
	want := func(name, file string, running ...string) string {
		t.Helper()
		got, err := downloadPath(name, running)
		if err != nil || got != filepath.Join(dir, file) {
			t.Errorf("%q: got %s %v, want %s", name, got, err, file)
		}
		return got
	}
	first := want("a.txt", "a.txt")
	second := want("a.txt", "a 2.txt", first) // not there yet, but on its way
	os.WriteFile(first, nil, 0o600)
	want("a.txt", "a 3.txt", second)
	want("../../x", "_.._x")
	want("", "download")
}
