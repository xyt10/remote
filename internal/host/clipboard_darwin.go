//go:build darwin

package host

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// macOS clipboard: pbpaste/pbcopy for the text, NSPasteboard's change
// counter to notice changes without running a process every poll.
type macClipboard struct{ env []string }

func newClipboard() Clipboard {
	// pbcopy/pbpaste use the locale's encoding; make sure it is UTF-8.
	return &macClipboard{env: append(os.Environ(), "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8")}
}

func (c *macClipboard) Seq() uint64 {
	if loadAppKit() != nil || nsPasteboardClass == 0 {
		return 0
	}
	pb := msgSendPtr(nsPasteboardClass, selGeneralPB)
	if pb == 0 {
		return 0
	}
	return uint64(msgSendPtr(pb, selChangeCount)) + 1
}

func (c *macClipboard) Read() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbpaste", "-Prefer", "txt")
	cmd.Env = c.env
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: MaxClipboard + 1}
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func (c *macClipboard) Write(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbcopy")
	cmd.Env = c.env
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
