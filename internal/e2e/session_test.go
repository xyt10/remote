package e2e

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// The window uses sessions directly: a password instead of a PIN, actions,
// and what happens on the host when the client leaves.
func TestSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var mu sync.Mutex
	var did []string
	h, _, _, url := setupWithCoord(t, ctx, false, 0, func(c *host.Config) {
		c.System = func(a string) error {
			mu.Lock()
			defer mu.Unlock()
			did = append(did, a)
			if a == stream.ActionSleep {
				return context.DeadlineExceeded
			}
			return nil
		}
	})
	done := func(a string) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return slices.Contains(did, a) }
	}
	if err := h.SetPassword("short"); err == nil {
		t.Error("took a short password")
	}
	if err := h.SetPassword("correct horse"); err != nil {
		t.Fatal(err)
	}

	cn, _ := startClient(t, ctx, url, "window")
	waitFor(t, "the host", func() bool { p, ok := cn.FindPeer("desk"); return ok && p.Online })
	cl := client.New(cn, logf(t))
	events := make(chan client.Event, 1000)
	frames := make(chan bool, 1000)
	open := func(o client.Options) *client.Session {
		o.Host, o.Video = "desk", stream.VideoParams{Codec: "jpeg", Width: 320, Height: 180, FPS: 20, BitrateKbps: 1000, Quality: 50}
		return cl.Open(ctx, o, client.Handler{Event: func(e client.Event) { events <- e }, Frame: func(client.Frame) bool {
			select {
			case frames <- true:
			default:
			}
			return true
		}})
	}
	wait := func(k client.EventKind) client.Event {
		t.Helper()
		for {
			select {
			case e := <-events:
				if e.Kind == k {
					return e
				}
				if e.Kind == client.EventError {
					t.Fatal(e.Error)
				}
			case <-ctx.Done():
				t.Fatalf("no %s", k)
			}
		}
	}

	s := open(client.Options{LockEnd: true})
	if f := wait(client.EventHello).Hello.Features; !slices.Contains(f, stream.FeaturePassword) {
		t.Errorf("features: %q", f)
	}
	wait(client.EventPairNeeded)
	s.Password("wrong horse")
	if e := wait(client.EventPairFailed); e.Error != "wrong password" {
		t.Errorf("%q", e.Error)
	}
	s.Password("correct horse")
	wait(client.EventPaired)
	wait(client.EventStarted)
	<-frames
	s.Action(stream.ActionPrivacyOn)
	waitFor(t, "privacy", done(stream.ActionPrivacyOn))
	s.Action(stream.ActionSleep)
	if e := wait(client.EventNotice); e.Notice != stream.NoticeFailed || e.Text != context.DeadlineExceeded.Error() {
		t.Errorf("%+v", e)
	}
	if done(stream.ActionLock)() {
		t.Error("locked while somebody watches")
	}
	s.Close()
	waitFor(t, "the lock", done(stream.ActionLock))
	waitFor(t, "the end of privacy", done(stream.ActionPrivacyOff))

	// Paired by now, and this time the screen stays as it is.
	mu.Lock()
	did = nil
	mu.Unlock()
	s = open(client.Options{})
	wait(client.EventStarted)
	s.Close()
	waitFor(t, "the end of privacy", done(stream.ActionPrivacyOff))
	if done(stream.ActionLock)() {
		t.Error("locked without being asked")
	}
	// A stream that cannot start again is over as well.
	mu.Lock()
	did = nil
	mu.Unlock()
	s = open(client.Options{LockEnd: true})
	wait(client.EventStarted)
	s.SetVideo(stream.VideoParams{Codec: "none"})
	for e := range events {
		if e.Kind == client.EventError {
			break
		}
	}
	s.Close()
	waitFor(t, "the lock", done(stream.ActionLock))
}
