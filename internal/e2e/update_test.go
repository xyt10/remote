package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// A paired client asks a host for its version and to update itself.
func TestUpdateHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var fail atomic.Value
	var got atomic.Value
	fail.Store("no network")
	var restarted atomic.Int32
	h, _, _, url := setupWithCoord(t, ctx, false, 0, func(c *host.Config) {
		c.Version = "0.8.0"
		c.Update = func(_ context.Context, program io.Reader, say func(done, total int64)) (string, error) {
			if program != nil {
				b, _ := io.ReadAll(program)
				got.Store(string(b))
			}
			if s := fail.Load().(string); s != "" {
				return "", errors.New(s)
			}
			if say != nil {
				say(1, 4)
				say(4, 4)
			}
			return "0.9.0", nil
		}
		c.Updated = func() { restarted.Add(1) }
	})
	cn, _ := startClient(t, ctx, url, "window")
	waitFor(t, "the host", func() bool { p, ok := cn.FindPeer("desk"); return ok && p.Online })
	cl := client.New(cn, logf(t))
	refused := func(what, want string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	v, err := cl.HostVersion(ctx, "desk")
	refused("version, not paired", "not paired", err)
	if v != "" {
		t.Errorf("told a stranger the version %q", v)
	}
	_, err = cl.UpdateHost(ctx, "desk", nil)
	refused("update, not paired", "not paired", err)

	h.SetPassword("correct horse")
	paired := make(chan bool, 1)
	s := cl.Open(ctx, client.Options{Host: "desk", Video: stream.VideoParams{Codec: "jpeg", Width: 320, Height: 180, FPS: 5, BitrateKbps: 1000}},
		client.Handler{Event: func(e client.Event) {
			if e.Kind == client.EventPaired {
				paired <- true
			}
		}, Frame: func(client.Frame) bool { return true }})
	s.Password("correct horse")
	select {
	case <-paired:
	case <-ctx.Done():
		t.Fatal("not paired")
	}
	s.Close()

	if v, err := cl.HostVersion(ctx, "desk"); v != "0.8.0" || err != nil {
		t.Errorf("version %q, %v", v, err)
	}
	_, err = cl.UpdateHost(ctx, "desk", nil)
	refused("failing update", "no network", err)

	// From this computer, with a copy of the program.
	admin := httptest.NewServer(h.AdminHandler())
	defer admin.Close()
	post := func(origin string) (int, string) {
		req, _ := http.NewRequest("POST", admin.URL+"/update", strings.NewReader("the program"))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if code, _ := post("https://example.com"); code != http.StatusForbidden || got.Load() != nil {
		t.Errorf("a web page may ask for an update: %d", code)
	}
	if code, b := post(""); code != http.StatusBadGateway || !strings.Contains(b, "no network") || got.Load() != "the program" {
		t.Errorf("%d %q, the host got %q", code, b, got.Load())
	}

	fail.Store("")
	if restarted.Load() != 0 {
		t.Error("started again without an update")
	}
	var seen []int64
	v, err = cl.UpdateHost(ctx, "desk", func(done, total int64) { seen = append(seen, done, total) })
	if v != "0.9.0" || err != nil || len(seen) != 4 || seen[0] != 1 || seen[1] != 4 {
		t.Errorf("%q, %v, progress %v", v, err, seen)
	}
	_, err = cl.UpdateHost(ctx, "desk", nil)
	refused("a second time", "already updating", err)
	waitFor(t, "the new program", func() bool { return restarted.Load() == 1 })
}

func TestUpdateNotAllowed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, _, _, _ := setupWithCoord(t, ctx, false, 0, func(c *host.Config) { c.Version = "0.8.0" })
	r := httptest.NewRequest("POST", "http://127.0.0.1/update", nil)
	w := httptest.NewRecorder()
	h.AdminHandler().ServeHTTP(w, r)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "cannot update itself") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
