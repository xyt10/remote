package host

import (
	"context"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// Clipboard is the host's text clipboard.
type Clipboard interface {
	// Seq changes whenever the clipboard may have changed. 0 means the
	// platform has no change counter and Read must be compared instead.
	Seq() uint64
	Read() (string, error)
	Write(text string) error
}

// SystemClipboard is this computer's clipboard; nil if there is none.
func SystemClipboard() Clipboard { return newClipboard() }

// MaxClipboard is the largest clipboard text synced, in bytes.
const MaxClipboard = stream.MaxClipboard

const clipboardPoll = 700 * time.Millisecond

// normalizeNewlines turns CRLF into LF, so the same text compares equal on
// every platform.
func normalizeNewlines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// setClipboard puts text from the client on the host clipboard.
func (h *Host) setClipboard(text string) {
	if h.clip == nil || len(text) > MaxClipboard {
		return
	}
	text = normalizeNewlines(text)
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	if text == h.clipLast {
		return
	}
	if err := h.clip.Write(text); err != nil {
		h.cfg.Logf("host: clipboard: %v", err)
		return
	}
	h.clipLast = text
}

// watchClipboard sends host clipboard changes to the client of s, starting
// with what is on it now.
func (h *Host) watchClipboard(ctx context.Context, s *session) {
	if h.clip == nil {
		return
	}
	t := time.NewTicker(clipboardPoll)
	defer t.Stop()
	lastSeq, first, warned := uint64(0), true, false
	for {
		if seq := h.clip.Seq(); first || seq == 0 || seq != lastSeq {
			lastSeq, first = seq, false
			text, err := h.clip.Read()
			if err != nil {
				if !warned {
					warned = true
					h.cfg.Logf("host: clipboard: %v", err)
				}
			} else {
				text = normalizeNewlines(text)
				h.clipMu.Lock()
				changed := text != h.clipLast && text != ""
				if changed {
					h.clipLast = text
				}
				h.clipMu.Unlock()
				if changed && len(text) <= MaxClipboard {
					s.ctrl.send(&stream.Msg{Type: stream.MsgClipboard, Text: text})
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
