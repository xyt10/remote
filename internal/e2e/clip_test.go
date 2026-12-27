package e2e

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/clip"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// Pictures and files on the clipboard, both ways.
func TestClipboardContent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cb := &richClipboard{fakeClipboard: fakeClipboard{seq: 1}}
	h, _, _, url := setupWithCoord(t, ctx, false, 0, func(c *host.Config) { c.Clipboard, c.NoClipboard = cb, false })
	h.SetPassword("correct horse")
	cn, _ := startClient(t, ctx, url, "window")
	waitFor(t, "the host", func() bool { p, ok := cn.FindPeer("desk"); return ok && p.Online })
	cl := client.New(cn, logf(t))

	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 640, 480)))
	picture := clip.Content{Image: b.Bytes()}
	pack := func(c clip.Content) *clip.Set {
		t.Helper()
		s, err := clip.Pack(c)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if err := cl.PutClip(ctx, "desk", pack(picture), nil); err == nil || !strings.Contains(err.Error(), "not paired") {
		t.Errorf("not paired: %v", err)
	}

	events := make(chan client.Event, 1000)
	s := cl.Open(ctx, client.Options{Host: "desk", ClipData: true, Video: stream.VideoParams{Codec: "jpeg", Width: 320, Height: 180, FPS: 5, BitrateKbps: 1000}},
		client.Handler{Event: func(e client.Event) { events <- e }, Frame: func(client.Frame) bool { return true }})
	wait := func(k client.EventKind) client.Event {
		t.Helper()
		for {
			select {
			case e := <-events:
				if e.Kind == k {
					return e
				}
			case <-ctx.Done():
				t.Fatalf("no %s", k)
			}
		}
	}
	s.Password("correct horse")
	wait(client.EventStarted)
	time.Sleep(time.Second) // the first look at the host's clipboard

	// To the host.
	if err := cl.PutClip(ctx, "desk", pack(picture), nil); err != nil {
		t.Fatal(err)
	}
	if c, _ := cb.ReadContent(); !bytes.Equal(c.Image, b.Bytes()) {
		t.Error("another picture arrived")
	}
	src := t.TempDir()
	big := bytes.Repeat([]byte("0123456789abcdef"), 400_000)
	os.WriteFile(filepath.Join(src, "大文件.bin"), big, 0o644)
	os.MkdirAll(filepath.Join(src, "folder", "in it"), 0o755)
	os.WriteFile(filepath.Join(src, "folder", "in it", "small"), []byte("small"), 0o644)
	files := clip.Content{Files: []string{filepath.Join(src, "大文件.bin"), filepath.Join(src, "folder")}}
	moved := 0
	if err := cl.PutClip(ctx, "desk", pack(files), func(n int) { moved += n }); err != nil {
		t.Fatal(err)
	}
	if moved != len(big)+5 {
		t.Errorf("progress ended at %d", moved)
	}
	same := func(c clip.Content) {
		t.Helper()
		if len(c.Files) != 2 {
			t.Fatalf("%q", c.Files)
		}
		if got, _ := os.ReadFile(c.Files[0]); !bytes.Equal(got, big) || filepath.Base(c.Files[0]) != "大文件.bin" {
			t.Errorf("%s has %d bytes", c.Files[0], len(got))
		}
		if got, _ := os.ReadFile(filepath.Join(c.Files[1], "in it", "small")); string(got) != "small" {
			t.Errorf("%q", got)
		}
	}
	c, _ := cb.ReadContent()
	same(c)
	if !strings.HasPrefix(c.Files[0], clip.Dir(home)) {
		t.Errorf("the host keeps it in %s", c.Files[0])
	}

	// From the host. What came from here is not sent back.
	cb.WriteContent(files)
	e := wait(client.EventClipboard)
	if e.Clip == nil || e.Clip.Kind != stream.ClipFiles || e.Clip.Count != 2 || e.Clip.Size != int64(len(big)+5) {
		t.Fatalf("%+v", e.Clip)
	}
	base := t.TempDir()
	got, err := cl.GetClip(ctx, "desk", e.Clip, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(got)
	cb.WriteContent(picture)
	old := e.Clip
	e = wait(client.EventClipboard)
	if got, err := cl.GetClip(ctx, "desk", e.Clip, base, nil); err != nil || !bytes.Equal(got.Image, b.Bytes()) {
		t.Errorf("the picture: %v", err)
	}
	if _, err := cl.GetClip(ctx, "desk", old, base, nil); err == nil || !strings.Contains(err.Error(), "has changed") {
		t.Errorf("what was there before: %v", err)
	}

	// Only while watching.
	s.Close()
	waitFor(t, "the host to notice", func() bool {
		_, err := cl.GetClip(ctx, "desk", e.Clip, base, nil)
		return err != nil && strings.Contains(err.Error(), "not allowed")
	})
}
