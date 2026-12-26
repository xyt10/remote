//go:build linux

package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/clip"
)

// Linux clipboard through the usual command line tools: wl-clipboard on
// Wayland, xclip or xsel on X11.
type cmdClipboard struct {
	read, write []string
	env         []string
	// Commands for other kinds of content, which end with the type; nil if
	// the tool knows only text.
	types, readType, writeType []string
}

func newClipboard() Clipboard {
	env := os.Environ()
	if os.Getenv("DISPLAY") == "" {
		env = append(env, "DISPLAY=:0")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			return &cmdClipboard{read: []string{"wl-paste", "--no-newline", "--type", "text"}, write: []string{"wl-copy", "--type", "text/plain"}, env: env,
				types: []string{"wl-paste", "--list-types"}, readType: []string{"wl-paste", "--type"}, writeType: []string{"wl-copy", "--type"}}
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		return &cmdClipboard{read: []string{"xclip", "-selection", "clipboard", "-o"}, write: []string{"xclip", "-selection", "clipboard", "-i"}, env: env,
			types: []string{"xclip", "-selection", "clipboard", "-o", "-t", "TARGETS"}, readType: []string{"xclip", "-selection", "clipboard", "-o", "-t"}, writeType: []string{"xclip", "-selection", "clipboard", "-i", "-t"}}
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		return &cmdClipboard{read: []string{"xsel", "--clipboard", "--output"}, write: []string{"xsel", "--clipboard", "--input"}, env: env}
	}
	return nil
}

func (c *cmdClipboard) Seq() uint64 { return 0 }

func (c *cmdClipboard) Read() (string, error) {
	b, err := c.output(c.read, MaxClipboard+1)
	return string(b), err
}

func (c *cmdClipboard) output(args []string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = c.env
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: limit}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, nil // empty, or nothing of this kind on the clipboard
		}
		return nil, err
	}
	return out.Bytes(), nil
}

func (c *cmdClipboard) Write(text string) error {
	return c.input(c.write, strings.NewReader(text))
}

func (c *cmdClipboard) textOnly() bool { return c.types == nil }

const gnomeFiles = "x-special/gnome-copied-files" // "copy" or "cut", then URLs

func (c *cmdClipboard) ReadContent() (got clip.Content, err error) {
	b, err := c.output(c.types, 64<<10)
	if err != nil {
		return got, err
	}
	types := strings.Fields(string(b))
	switch {
	case slices.Contains(types, "text/uri-list"), slices.Contains(types, gnomeFiles):
		t := "text/uri-list"
		if !slices.Contains(types, t) {
			t = gnomeFiles
		}
		if b, err = c.output(append(slices.Clone(c.readType), t), 4<<20); err != nil {
			return got, err
		}
		for _, l := range strings.Fields(string(b)) {
			if u, err := url.Parse(l); err == nil && u.Scheme == "file" {
				got.Files = append(got.Files, u.Path)
			}
		}
		if got.Files != nil {
			return got, nil
		}
		got.Text, err = c.Read() // links to somewhere else
	case slices.Contains(types, "image/png") && !slices.Contains(types, "UTF8_STRING") && !slices.Contains(types, "text/plain"):
		got.Image, err = c.output(append(slices.Clone(c.readType), "image/png"), clip.MaxImage+1)
	default:
		got.Text, err = c.Read()
	}
	return got, err
}

func (c *cmdClipboard) WriteContent(v clip.Content) error {
	switch {
	case v.Kind() == "":
		return c.Write(v.Text)
	case len(v.Image) > 0:
		return c.input(append(slices.Clone(c.writeType), "image/png"), bytes.NewReader(v.Image))
	}
	// The tools offer a single type; this is the one the file manager wants.
	t, lines := gnomeFiles, []string{"copy"}
	if d := os.Getenv("XDG_CURRENT_DESKTOP"); strings.Contains(d, "KDE") || strings.Contains(d, "LXQt") {
		t, lines = "text/uri-list", nil
	}
	for _, f := range v.Files {
		lines = append(lines, (&url.URL{Scheme: "file", Path: f}).String())
	}
	return c.input(append(slices.Clone(c.writeType), t), strings.NewReader(strings.Join(lines, "\n")))
}

func (c *cmdClipboard) input(args []string, in io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The tools fork a process that keeps owning the selection; it must not
	// hold our pipes open, so no output is captured.
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = c.env
	cmd.Stdin = in
	return cmd.Run()
}
