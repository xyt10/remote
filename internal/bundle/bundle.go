// Package bundle holds the third-party programs that release builds carry
// inside the executable: ffmpeg for every platform, and the driver
// installers a host needs (ViGEmBus on Windows for gamepads, BlackHole on
// macOS for system audio).
//
// scripts/build.sh downloads them for each target into assets/ and builds
// with the "bundle" tag, which embeds that directory. Plain `go build`
// embeds nothing and everything here reports ErrNotBundled.
//
// Embedded files are gzip compressed. They are unpacked on first use into
// the user cache directory, checked against the SHA-256 recorded at build
// time, and reused afterwards.
package bundle

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// Asset ids.
const (
	FFmpeg    = "ffmpeg"
	ViGEmBus  = "vigembus"  // Windows gamepad driver installer
	BlackHole = "blackhole" // macOS loopback audio driver installer (.pkg)
)

// ErrNotBundled means this build does not carry the asset.
var ErrNotBundled = errors.New("not included in this build")

// File describes one embedded asset.
type File struct {
	Path    string `json:"path"`    // gzip file inside assets/
	Name    string `json:"name"`    // file name once unpacked
	SHA256  string `json:"sha256"`  // of the unpacked file
	Size    int64  `json:"size"`    // of the unpacked file
	Exec    bool   `json:"exec"`    // mark executable
	Version string `json:"version"` // for display
}

// Manifest lists the embedded assets.
type Manifest struct {
	Target string          `json:"target"` // GOOS/GOARCH it was made for
	Files  map[string]File `json:"files"`
}

var (
	manifestOnce sync.Once
	manifest     Manifest
	manifestErr  error
	extractMu    sync.Mutex
)

func readManifest(fsys fs.FS) (Manifest, error) {
	var m Manifest
	b, err := fs.ReadFile(fsys, "assets/manifest.json")
	if errors.Is(err, fs.ErrNotExist) {
		return m, ErrNotBundled
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("bundle manifest: %w", err)
	}
	return m, nil
}

func loaded() (Manifest, error) {
	manifestOnce.Do(func() { manifest, manifestErr = readManifest(assets) })
	return manifest, manifestErr
}

// Has reports whether the asset is embedded.
func Has(id string) bool {
	m, err := loaded()
	if err != nil {
		return false
	}
	_, ok := m.Files[id]
	return ok
}

// Info returns the description of an embedded asset.
func Info(id string) (File, bool) {
	m, err := loaded()
	if err != nil {
		return File{}, false
	}
	f, ok := m.Files[id]
	return f, ok
}

// Path unpacks the asset (once) and returns where it is on disk.
func Path(id string) (string, error) {
	m, err := loaded()
	if err != nil {
		return "", err
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return extract(assets, m, id, filepath.Join(dir, "remote", "bundle"))
}

// Notices returns the license and source notices of the embedded programs.
func Notices() string {
	var b strings.Builder
	if n, err := fs.ReadFile(assets, "assets/NOTICE.txt"); err == nil {
		b.Write(n)
	}
	entries, _ := fs.ReadDir(assets, "assets/licenses")
	for _, e := range entries {
		t, err := fs.ReadFile(assets, path.Join("assets/licenses", e.Name()))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n\n===== %s =====\n\n%s", e.Name(), t)
	}
	return b.String()
}

// extract writes asset id into root/<hash>/<name> unless a verified copy is
// already there.
func extract(fsys fs.FS, m Manifest, id, root string) (string, error) {
	f, ok := m.Files[id]
	if !ok {
		return "", ErrNotBundled
	}
	if len(f.SHA256) != 64 || f.Name == "" || strings.ContainsAny(f.Name, `/\`) {
		return "", fmt.Errorf("bundle: bad manifest entry for %s", id)
	}
	dir := filepath.Join(root, f.SHA256[:16])
	dst := filepath.Join(dir, f.Name)
	marker := dst + ".ok"

	extractMu.Lock()
	defer extractMu.Unlock()
	if st, err := os.Stat(dst); err == nil && st.Size() == f.Size {
		if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == f.SHA256 {
			return dst, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	src, err := fsys.Open(path.Join("assets", f.Path))
	if err != nil {
		return "", fmt.Errorf("bundle: %s: %w", id, err)
	}
	defer src.Close()
	zr, err := gzip.NewReader(src)
	if err != nil {
		return "", fmt.Errorf("bundle: %s: %w", id, err)
	}
	tmp, err := os.CreateTemp(dir, f.Name+".*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), zr)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("bundle: unpacking %s: %w", id, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); n != f.Size || got != f.SHA256 {
		return "", fmt.Errorf("bundle: %s is corrupt (sha256 %s, want %s)", id, got, f.SHA256)
	}
	mode := os.FileMode(0o644)
	if f.Exec {
		mode = 0o755
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return "", err
	}
	os.Remove(dst) // Windows cannot rename over an existing file
	if err := os.Rename(tmp.Name(), dst); err != nil {
		// Another process may be using a copy it just unpacked.
		if st, serr := os.Stat(dst); serr == nil && st.Size() == f.Size {
			return dst, os.WriteFile(marker, []byte(f.SHA256), 0o644)
		}
		return "", err
	}
	if err := os.WriteFile(marker, []byte(f.SHA256), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
