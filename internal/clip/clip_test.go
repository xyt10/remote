package clip

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/xyt10/remote/internal/stream"
)

func write(t *testing.T, path, text string) string {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

func carry(t *testing.T, c Content, base string) Content {
	t.Helper()
	s, err := Pack(c)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := s.Send(&b); err != nil {
		t.Fatal(err)
	}
	if int64(b.Len()) != s.Size {
		t.Errorf("sent %d bytes, announced %d", b.Len(), s.Size)
	}
	got, err := Receive(&b, s.Kind, s.Entries, base)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFiles(t *testing.T) {
	src, base := t.TempDir(), filepath.Join(t.TempDir(), "x", "y")
	a := write(t, filepath.Join(src, "one", "报告.txt"), "first")
	b := write(t, filepath.Join(src, "two", "报告.txt"), "second")
	empty := write(t, filepath.Join(src, "empty"), "")
	write(t, filepath.Join(src, "folder", "deep", "z.bin"), strings.Repeat("z", 100_000))
	os.MkdirAll(filepath.Join(src, "folder", "nothing in it"), 0o755)
	if runtime.GOOS != "windows" {
		os.Symlink("/etc/passwd", filepath.Join(src, "folder", "link"))
	}
	c := Content{Files: []string{a, b, empty, filepath.Join(src, "folder")}}
	got := carry(t, c, base)
	if len(got.Files) != 4 {
		t.Fatalf("%q", got.Files)
	}
	if n := filepath.Base(got.Files[1]); n != "报告 (2).txt" {
		t.Errorf("second name %q", n)
	}
	if read(t, got.Files[0]) != "first" || read(t, got.Files[1]) != "second" || read(t, got.Files[2]) != "" {
		t.Error("other contents")
	}
	if len(read(t, filepath.Join(got.Files[3], "deep", "z.bin"))) != 100_000 {
		t.Error("the file in the folder")
	}
	if _, err := os.Stat(filepath.Join(got.Files[3], "nothing in it")); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(got.Files[3], "link")); err == nil {
		t.Error("took a link")
	}
	was, _ := os.Stat(a)
	if is, _ := os.Stat(got.Files[0]); is.ModTime().Unix() != was.ModTime().Unix() {
		t.Error("another time")
	}
	if c.ID() == got.ID() || c.ID() != c.ID() {
		t.Error("ID")
	}
	// Only the last ones stay.
	for range 4 {
		got = carry(t, c, base)
	}
	es, _ := os.ReadDir(base)
	if len(es) != keep+1 || read(t, got.Files[0]) != "first" {
		t.Errorf("%d sets are kept", len(es))
	}
}

func TestImage(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 5, 5)))
	got := carry(t, Content{Image: b.Bytes()}, "")
	if !bytes.Equal(got.Image, b.Bytes()) {
		t.Error("another picture")
	}
	for _, bad := range []string{"", "no picture"} {
		if _, err := Receive(strings.NewReader(bad), stream.ClipImage, []stream.FileEntry{{Size: 10}}, ""); err == nil {
			t.Errorf("took %q", bad)
		}
	}
}

// Nothing a sender says leads out of the folder.
func TestReceiveHostile(t *testing.T) {
	top := t.TempDir()
	base := filepath.Join(top, "base")
	for _, name := range []string{"../../evil", "/evil", `..\evil`, "C:evil", "..", "a/../../../evil", "", "nul/../x"} {
		c, err := Receive(strings.NewReader("evil"), stream.ClipFiles, []stream.FileEntry{{Name: "a", Dir: true}, {Name: name, Size: 4}}, base)
		if err != nil {
			continue
		}
		for _, p := range c.Files {
			if !strings.HasPrefix(p, base+string(filepath.Separator)) {
				t.Errorf("%q leads to %s", name, p)
			}
		}
	}
	es, _ := os.ReadDir(top)
	if len(es) != 1 {
		t.Errorf("%v", es)
	}
	// Cut off: nothing is left behind.
	before, _ := os.ReadDir(base)
	if _, err := Receive(strings.NewReader("ev"), stream.ClipFiles, []stream.FileEntry{{Name: "a", Size: 4}}, base); err == nil {
		t.Error("took half a file")
	}
	if after, _ := os.ReadDir(base); len(after) > len(before) {
		t.Error("half a file is left")
	}
}

// What was copied has to arrive whole or not at all.
func TestChangedFile(t *testing.T) {
	for _, now := range []string{"longer than before", "short"} {
		p := write(t, filepath.Join(t.TempDir(), "log.txt"), "before it")
		s, err := Pack(Content{Files: []string{p}})
		if err != nil {
			t.Fatal(err)
		}
		write(t, p, now)
		var b bytes.Buffer
		if err := s.Send(&b); err == nil {
			t.Errorf("%q was sent", now)
		}
		if got, err := Receive(&b, s.Kind, s.Entries, t.TempDir()); err == nil {
			t.Errorf("%q arrived: %v", now, got)
		}
	}
}

// A small PNG can say that it is huge.
func TestHugeImage(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)))
	huge := b.Bytes()
	binary.BigEndian.PutUint32(huge[16:], 60000)
	binary.BigEndian.PutUint32(huge[20:], 60000)
	binary.BigEndian.PutUint32(huge[29:], crc32.ChecksumIEEE(huge[12:29]))
	if p, err := png.DecodeConfig(bytes.NewReader(huge)); err != nil || p.Width != 60000 {
		t.Fatal(p, err)
	}
	if _, err := Pack(Content{Image: huge}); err == nil {
		t.Error("it would be sent")
	}
	entries := []stream.FileEntry{{Name: "image.png", Size: int64(len(huge))}}
	if _, err := Receive(bytes.NewReader(huge), stream.ClipImage, entries, t.TempDir()); err == nil {
		t.Error("it was taken")
	}
}
