package bundle

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/fstest"
)

func gz(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

func TestExtract(t *testing.T) {
	data := bytes.Repeat([]byte("ffmpeg"), 1000)
	sum := sha256.Sum256(data)
	m := Manifest{Files: map[string]File{
		FFmpeg: {Path: "ffmpeg.gz", Name: "ffmpeg", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Exec: true},
		"bad":  {Path: "bad.gz", Name: "bad", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))},
	}}
	fsys := fstest.MapFS{
		"assets/ffmpeg.gz": {Data: gz(data)},
		"assets/bad.gz":    {Data: gz([]byte("tampered"))},
	}
	root := t.TempDir()
	p, err := extract(fsys, m, FFmpeg, root)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	if st, _ := os.Stat(p); runtime.GOOS != "windows" && st.Mode()&0o111 == 0 {
		t.Fatal("not executable")
	}
	// Second call reuses the verified copy.
	before, _ := os.Stat(p)
	if p2, err := extract(fsys, m, FFmpeg, root); err != nil || p2 != p {
		t.Fatal(p2, err)
	}
	if after, _ := os.Stat(p); !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("unpacked again")
	}
	// A damaged copy on disk is replaced.
	os.WriteFile(p, bytes.Repeat([]byte("x"), len(data)), 0o755)
	os.Remove(p + ".ok")
	if _, err := extract(fsys, m, FFmpeg, root); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, data) {
		t.Fatal("damaged copy kept")
	}
	// Corrupt embedded data is refused and leaves nothing behind.
	if _, err := extract(fsys, m, "bad", root); err == nil {
		t.Fatal("corrupt asset accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(p), "bad")); err == nil {
		t.Fatal("corrupt asset written")
	}
	if _, err := extract(fsys, m, "missing", root); !errors.Is(err, ErrNotBundled) {
		t.Fatal(err)
	}
}

func TestNotBundledByDefault(t *testing.T) {
	if Has(FFmpeg) {
		t.Skip("built with the bundle tag")
	}
	if _, err := Path(FFmpeg); !errors.Is(err, ErrNotBundled) {
		t.Fatal(err)
	}
}
