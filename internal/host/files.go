package host

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/stream"
)

// File transfer, like the file managers of common remote desktop tools:
// a paired client can browse the host's files, download them, and upload
// files to the host. Each operation runs on its own QUIC stream, so a big
// transfer never holds up the control stream or input.

const maxListEntries = 10000

func fileErr(s *quic.Stream, err error) {
	stream.WriteMsg(s, &stream.Msg{Type: stream.MsgFileResult, Error: err.Error()})
}

func (h *Host) serveFile(s *quic.Stream, from string, m *stream.Msg) {
	defer s.Close()
	if h.cfg.NoFiles {
		s.CancelRead(0)
		fileErr(s, errors.New("file transfer is turned off on this host"))
		return
	}
	err := asUser(func(home string) error {
		switch m.Type {
		case stream.MsgFileList:
			return h.fileList(s, joinPath(home, m.Path, m.Text))
		case stream.MsgFileGet:
			return h.fileGet(s, from, joinPath(home, m.Path, m.Text))
		case stream.MsgFilePut:
			dir := m.Path
			if dir == "" {
				dir = h.downloadsDir(home)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			return h.filePut(s, from, dir, m.Text, m.Size)
		}
		return nil
	})
	if err != nil {
		s.CancelRead(0)
		fileErr(s, err)
	}
}

// homeDir is where browsing starts.
func homeDir() string {
	if d, err := os.UserHomeDir(); err == nil {
		return d
	}
	return string(filepath.Separator)
}

// joinPath resolves an entry name of a listing (name may be empty). The
// client never has to know the host's path syntax.
func joinPath(home, dir, name string) string {
	switch {
	case dir == "" && name == "":
		return home
	case name == "":
		return dir
	case dir == "/" && runtime.GOOS == "windows":
		return name // a drive, "C:\"
	case dir == "":
		dir = home
	}
	return filepath.Join(dir, name)
}

// downloadsDir is where uploads go by default.
func (h *Host) downloadsDir(home string) string {
	if h.cfg.FilesDir != "" {
		return h.cfg.FilesDir
	}
	return filepath.Join(home, "Downloads")
}

func (h *Host) fileList(s *quic.Stream, path string) error {
	res := &stream.Msg{Type: stream.MsgFileResult, OK: true}
	if runtime.GOOS == "windows" && path == "/" {
		// The top: the drives.
		res.Path = "/"
		for _, d := range driveRoots() {
			res.Entries = append(res.Entries, stream.FileEntry{Name: d, Dir: true})
		}
		return stream.WriteMsg(s, res)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	res.Path = path
	if parent := filepath.Dir(path); parent != path {
		res.Parent = parent
	} else if runtime.GOOS == "windows" {
		res.Parent = "/"
	}
	for _, e := range ents {
		if len(res.Entries) >= maxListEntries {
			break
		}
		fe := stream.FileEntry{Name: e.Name(), Dir: e.IsDir()}
		if info, err := e.Info(); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if t, err := os.Stat(filepath.Join(path, e.Name())); err == nil {
					info = t
					fe.Dir = t.IsDir()
				}
			}
			fe.MTime = info.ModTime().Unix()
			if !fe.Dir {
				fe.Size = info.Size()
			}
		}
		res.Entries = append(res.Entries, fe)
	}
	sort.Slice(res.Entries, func(i, j int) bool {
		a, b := res.Entries[i], res.Entries[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return stream.WriteMsg(s, res)
}

func (h *Host) fileGet(s *quic.Stream, from, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if err := stream.WriteMsg(s, &stream.Msg{Type: stream.MsgFileResult, OK: true, Path: info.Name(), Size: info.Size()}); err != nil {
		return nil
	}
	h.cfg.Logf("host: %s is downloading %s (%s)", from, path, humanSize(info.Size()))
	if _, err := io.CopyN(s, f, info.Size()); err != nil {
		s.CancelWrite(1) // the client sees a truncated download as an error
	}
	return nil
}

// cleanName turns a file name from the client into a safe base name.
func cleanName(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	name = name[strings.LastIndex(name, "/")+1:]
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ") // Windows drops these anyway
	if name == "" || name == "." || name == ".." {
		return "", errors.New("bad file name")
	}
	return name, nil
}

// reservePath claims dir/name, or "name (2).ext" ... if that is taken, by
// creating an empty placeholder: two uploads of the same name at once can
// never pick the same file, and nothing that exists is overwritten.
func reservePath(dir, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	p := filepath.Join(dir, name)
	for i := 2; i < 10000; i++ {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			f.Close()
			return p, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
	}
	return "", errors.New("too many files with this name")
}

func (h *Host) filePut(s *quic.Stream, from, dir, name string, size int64) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	if size < 0 {
		return errors.New("bad size")
	}
	tmp, err := os.CreateTemp(dir, ".remote-upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	start := time.Now()
	n, err := io.CopyN(tmp, s, size)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if n < size && (errors.Is(err, io.EOF) || isStreamCanceled(err)) {
			return errors.New("upload interrupted")
		}
		return err
	}
	dst, err := reservePath(dir, name)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil { // replaces our placeholder
		os.Remove(dst)
		return err
	}
	h.cfg.Logf("host: %s uploaded %s (%s in %s)", from, dst, humanSize(size), time.Since(start).Round(time.Millisecond))
	return stream.WriteMsg(s, &stream.Msg{Type: stream.MsgFileResult, OK: true, Path: dst, Size: size})
}

func isStreamCanceled(err error) bool {
	var se *quic.StreamError
	return errors.As(err, &se)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
