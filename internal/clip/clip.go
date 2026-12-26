// Package clip carries what is on a clipboard to another computer: text,
// a picture, or files with their folders.
package clip

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// Content is what is on a clipboard: one of the three, or nothing.
type Content struct {
	Text  string
	Image []byte   // a PNG
	Files []string // paths of files and folders
}

// Limits. The list of the files has to fit into one message.
const (
	MaxImage   = 64 << 20
	maxPixels  = 128 << 20 // three 8K monitors side by side fit
	maxEntries = 3000
	maxNames   = 600 << 10
)

// Kind is stream.ClipImage, stream.ClipFiles or "".
func (c Content) Kind() string {
	switch {
	case len(c.Files) > 0:
		return stream.ClipFiles
	case len(c.Image) > 0:
		return stream.ClipImage
	}
	return ""
}

// ID tells contents apart. Files are the same as long as nobody writes to
// them.
func (c Content) ID() string {
	switch c.Kind() {
	case stream.ClipImage:
		return fmt.Sprintf("\x00image %x", sha256.Sum256(c.Image))
	case stream.ClipFiles:
		h := sha256.New()
		for _, p := range c.Files {
			fmt.Fprintf(h, "%q", p)
			if st, err := os.Stat(p); err == nil {
				fmt.Fprint(h, st.Size(), st.ModTime().UnixNano())
			}
		}
		return fmt.Sprintf("\x00files %x", h.Sum(nil))
	}
	return c.Text
}

// Set is a picture or files, ready to be sent.
type Set struct {
	Kind    string
	Entries []stream.FileEntry // names with "/", folders before what is in them
	Size    int64
	Count   int // files and folders that were selected

	image []byte
	paths []string // of the entries
}

// Pack looks up what there is to send.
func Pack(c Content) (*Set, error) {
	switch c.Kind() {
	case stream.ClipImage:
		n := int64(len(c.Image))
		if n > MaxImage || !goodImage(c.Image) {
			return nil, errors.New("the picture is too big or damaged")
		}
		return &Set{Kind: stream.ClipImage, Entries: []stream.FileEntry{{Name: "image.png", Size: n}}, Size: n, Count: 1, image: c.Image}, nil
	case stream.ClipFiles:
	default:
		return nil, errors.New("nothing to send")
	}
	s := &Set{Kind: stream.ClipFiles}
	names, taken := 0, map[string]bool{}
	add := func(name, p string, st fs.FileInfo) error {
		if names += len(name) + 60; len(s.Entries) >= maxEntries || names > maxNames {
			return errors.New("too many files")
		}
		e := stream.FileEntry{Name: name, Dir: st.IsDir(), MTime: st.ModTime().Unix()}
		if !e.Dir {
			e.Size = st.Size()
		}
		s.Entries, s.paths, s.Size = append(s.Entries, e), append(s.paths, p), s.Size+e.Size
		return nil
	}
	for _, root := range c.Files {
		st, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() && !st.Mode().IsRegular() {
			continue
		}
		// Files of different folders can have the same name.
		name := cleanName(filepath.Base(root))
		ext := path.Ext(name)
		for i := 2; taken[strings.ToLower(name)]; i++ {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(cleanName(filepath.Base(root)), ext), i, ext)
		}
		taken[strings.ToLower(name)] = true
		s.Count++
		if !st.IsDir() {
			if err := add(name, root, st); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && !d.Type().IsRegular() {
				return nil // no links, which could lead anywhere
			}
			st, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			return add(path.Join(name, filepath.ToSlash(rel)), p, st)
		})
		if err != nil {
			return nil, err
		}
	}
	if s.Count == 0 {
		return nil, errors.New("nothing to send")
	}
	return s, nil
}

// Send writes the data of all entries, one after the other.
func (s *Set) Send(w io.Writer) error {
	if s.Kind == stream.ClipImage {
		_, err := w.Write(s.image)
		return err
	}
	for i, e := range s.Entries {
		if e.Dir {
			continue
		}
		if err := sendFile(w, s.paths[i], e.Size); err != nil {
			return err
		}
	}
	return nil
}

func sendFile(w io.Writer, path string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// The other side expects the size of when it was copied. Before the
	// first byte, so that it does not take a part for the whole.
	if st, err := f.Stat(); err != nil {
		return err
	} else if st.Size() != size {
		return fmt.Errorf("%s has changed since it was copied: %d bytes, not %d", filepath.Base(path), st.Size(), size)
	}
	if n, err := io.CopyN(w, f, size); err == io.EOF {
		return fmt.Errorf("%s has become shorter: %d of %d bytes", filepath.Base(path), n, size)
	} else if err != nil {
		return err
	}
	return nil
}

// cleanName turns one part of a path from another computer into a name that
// is harmless on this one.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	if t := strings.TrimRight(name, ". "); t != name || t == "" { // Windows drops these anyway
		name = t + "_"
	}
	return name
}

// goodImage tells whether b is a PNG that can be unpacked without using up
// the memory: a small file can hold a huge picture.
func goodImage(b []byte) bool {
	p, err := png.DecodeConfig(bytes.NewReader(b))
	return err == nil && int64(p.Width)*int64(p.Height) <= maxPixels
}

// Receive reads what Send wrote for these entries. Files go to a folder of
// their own in base, where only the last few are kept.
func Receive(r io.Reader, kind string, entries []stream.FileEntry, base string) (c Content, err error) {
	if kind == stream.ClipImage {
		if len(entries) != 1 || entries[0].Size <= 0 || entries[0].Size > MaxImage {
			return c, errors.New("bad picture")
		}
		b, err := io.ReadAll(io.LimitReader(r, entries[0].Size))
		if err != nil {
			return c, err
		}
		if int64(len(b)) != entries[0].Size || !goodImage(b) {
			return c, errors.New("bad picture")
		}
		return Content{Image: b}, nil
	}
	if kind != stream.ClipFiles || len(entries) == 0 || len(entries) > maxEntries {
		return c, errors.New("bad list of files")
	}
	dir, err := freshDir(base)
	if err != nil {
		return c, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	for _, e := range entries {
		parts := strings.Split(e.Name, "/")
		for i := range parts {
			parts[i] = cleanName(parts[i])
		}
		p := filepath.Join(append([]string{dir}, parts...)...)
		if len(parts) == 1 {
			c.Files = append(c.Files, p)
		}
		if e.Dir {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return Content{}, err
			}
			continue
		}
		if e.Size < 0 {
			return Content{}, errors.New("bad list of files")
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return Content{}, err
		}
		_, err = io.CopyN(f, r, e.Size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return Content{}, err
		}
		if e.MTime > 0 {
			t := time.Unix(e.MTime, 0)
			os.Chtimes(p, t, t)
		}
	}
	if len(c.Files) == 0 {
		return c, errors.New("bad list of files")
	}
	return c, nil
}

// keep is how many sets of files stay: one may still be being pasted.
const keep = 2

// freshDir makes base/<number> and deletes the oldest ones.
func freshDir(base string) (string, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	es, err := os.ReadDir(base)
	if err != nil {
		return "", err
	}
	var have []int
	for _, e := range es {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > 0 && e.IsDir() {
			have = append(have, n)
		}
	}
	slices.Sort(have)
	next := 1
	if len(have) > 0 {
		next = have[len(have)-1] + 1
	}
	for len(have) > keep {
		os.RemoveAll(filepath.Join(base, strconv.Itoa(have[0])))
		have = have[1:]
	}
	dir := filepath.Join(base, strconv.Itoa(next))
	return dir, os.Mkdir(dir, 0o700)
}

// Dir is where files that came by way of the clipboard are kept, for a user
// with this home directory.
func Dir(home string) string { return filepath.Join(home, cacheDir, "Remote clipboard") }
