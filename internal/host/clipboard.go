package host

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/clip"
	"github.com/xyt10/remote/internal/key"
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

// RichClipboard also holds pictures and files.
type RichClipboard interface {
	Clipboard
	// ReadContent returns the best kind there is: files, then text, then a
	// picture.
	ReadContent() (clip.Content, error)
	WriteContent(clip.Content) error
}

// Rich is c if it can hold more than text, else nil.
func Rich(c Clipboard) RichClipboard {
	if t, ok := c.(interface{ textOnly() bool }); ok && t.textOnly() {
		return nil
	}
	r, _ := c.(RichClipboard)
	return r
}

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
	h.clipLast, h.offer = text, nil
}

// clipOffer is a picture or files that the client may fetch.
type clipOffer struct {
	id      int64
	content clip.Content
	set     *clip.Set
}

// watchClipboard sends host clipboard changes to the client of s, starting
// with the text that is on it now.
func (h *Host) watchClipboard(ctx context.Context, s *session) {
	if h.clip == nil {
		return
	}
	read := func() (clip.Content, error) {
		text, err := h.clip.Read()
		return clip.Content{Text: text}, err
	}
	if r := Rich(h.clip); r != nil && s.clipData {
		read = r.ReadContent
	}
	t := time.NewTicker(clipboardPoll)
	defer t.Stop()
	lastSeq, first, warned := uint64(0), true, false
	for {
		if seq := h.clip.Seq(); first || seq == 0 || seq != lastSeq {
			c, err := read()
			if first && c.Kind() != "" {
				// Clients start with a picture or files of their own.
				h.clipboardNews(c, seq)
				err, c = nil, clip.Content{}
			}
			lastSeq, first = seq, false
			if err != nil {
				if !warned {
					warned = true
					h.cfg.Logf("host: clipboard: %v", err)
				}
			} else if m := h.clipboardNews(c, seq); m != nil {
				s.ctrl.send(m)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// clipboardNews is what to tell the client about the clipboard, nil if that
// is nothing new.
func (h *Host) clipboardNews(c clip.Content, seq uint64) *stream.Msg {
	c.Text = normalizeNewlines(c.Text)
	if c.Kind() == stream.ClipFiles && h.cfg.NoFiles {
		return nil
	}
	var id string
	asUser(func(string) error { id = c.ID(); return nil }) // looks at the files
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	if id == h.clipLast || id == "" || seq != 0 && seq != h.clip.Seq() { // changed meanwhile: next time
		return nil
	}
	h.clipLast, h.offer = id, nil
	if c.Kind() == "" {
		if len(c.Text) > MaxClipboard {
			return nil
		}
		return &stream.Msg{Type: stream.MsgClipboard, Text: c.Text}
	}
	o := &clipOffer{id: time.Now().UnixNano(), content: c}
	err := asUser(func(string) (err error) { o.set, err = clip.Pack(c); return err })
	if err != nil {
		h.cfg.Logf("host: clipboard: %v", err)
		return nil
	}
	h.offer = o
	return &stream.Msg{Type: stream.MsgClipboard, Kind: o.set.Kind, T: o.id, Size: o.set.Size, Count: o.set.Count}
}

// serveClip carries a picture or files of the clipboard, for the client that
// is watching.
func (h *Host) serveClip(s *quic.Stream, from string, peer key.Public, m *stream.Msg) {
	defer s.Close()
	err := h.clipAllowed(peer, m.Kind)
	if err == nil && m.Type == stream.MsgClipGet {
		err = h.clipGet(s, from, m.T)
	} else if err == nil {
		err = h.clipPut(s, from, m)
	}
	if err != nil {
		s.CancelRead(0)
		fileErr(s, err)
	}
}

func (h *Host) clipAllowed(peer key.Public, kind string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.pairing.IsPaired(peer):
		return errors.New("not paired: connect to this host once to pair")
	case Rich(h.clip) == nil || kind == stream.ClipFiles && h.cfg.NoFiles:
		return errors.New("not allowed")
	case h.watcher != peer:
		return errors.New("not allowed: another client is watching")
	}
	return nil
}

func (h *Host) clipGet(s *quic.Stream, from string, id int64) error {
	h.clipMu.Lock()
	o := h.offer
	h.clipMu.Unlock()
	if o == nil || o.id != id {
		return errors.New("the clipboard has changed")
	}
	if err := stream.WriteMsg(s, &stream.Msg{Type: stream.MsgFileResult, OK: true, Kind: o.set.Kind, Entries: o.set.Entries, Size: o.set.Size}); err != nil {
		return nil
	}
	h.cfg.Logf("host: %s gets the clipboard: %d %s (%s)", from, o.set.Count, o.set.Kind, humanSize(o.set.Size))
	if err := asUser(func(string) error { return o.set.Send(s) }); err != nil {
		h.cfg.Logf("host: clipboard: %v", err)
		s.CancelWrite(1) // the client sees that it is cut off
	}
	return nil
}

func (h *Host) clipPut(s *quic.Stream, from string, m *stream.Msg) error {
	var c clip.Content
	var id string
	receive := func(home string) (err error) {
		if c, err = clip.Receive(s, m.Kind, m.Entries, clip.Dir(home)); err == nil {
			id = c.ID()
		}
		return err
	}
	var err error
	if m.Kind == stream.ClipImage {
		err = receive("")
	} else {
		err = asUser(receive)
	}
	if err != nil {
		return err
	}
	h.clipMu.Lock()
	defer h.clipMu.Unlock()
	if err := Rich(h.clip).WriteContent(c); err != nil {
		return err
	}
	h.clipLast, h.offer = id, nil
	h.cfg.Logf("host: %s put %s on the clipboard", from, m.Kind)
	return stream.WriteMsg(s, &stream.Msg{Type: stream.MsgFileResult, OK: true})
}
