//go:build linux

package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Linux clipboard through the usual command line tools: wl-clipboard on
// Wayland, xclip or xsel on X11.
type cmdClipboard struct {
	read, write []string
	env         []string
}

func newClipboard() Clipboard {
	env := os.Environ()
	if os.Getenv("DISPLAY") == "" {
		env = append(env, "DISPLAY=:0")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			return &cmdClipboard{read: []string{"wl-paste", "--no-newline", "--type", "text"}, write: []string{"wl-copy", "--type", "text/plain"}, env: env}
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		return &cmdClipboard{read: []string{"xclip", "-selection", "clipboard", "-o"}, write: []string{"xclip", "-selection", "clipboard", "-i"}, env: env}
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		return &cmdClipboard{read: []string{"xsel", "--clipboard", "--output"}, write: []string{"xsel", "--clipboard", "--input"}, env: env}
	}
	return nil
}

func (c *cmdClipboard) Seq() uint64 { return 0 }

func (c *cmdClipboard) Read() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.read[0], c.read[1:]...)
	cmd.Env = c.env
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: MaxClipboard + 1}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", nil // empty, or no text on the clipboard
		}
		return "", err
	}
	return out.String(), nil
}

func (c *cmdClipboard) Write(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The tools fork a process that keeps owning the selection; it must not
	// hold our pipes open, so no output is captured.
	cmd := exec.CommandContext(ctx, c.write[0], c.write[1:]...)
	cmd.Env = c.env
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
