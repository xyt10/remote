// Package e2e runs a coordinator, a host and a client in one process and
// drives a whole session through the client's browser API.
package e2e

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
)

type recInjector struct {
	mu       sync.Mutex
	events   []stream.InputEvent
	releases int
}

func (r *recInjector) Inject(e *stream.InputEvent) {
	r.mu.Lock()
	r.events = append(r.events, *e)
	r.mu.Unlock()
}
func (r *recInjector) ReleaseAll() {
	r.mu.Lock()
	r.releases++
	r.mu.Unlock()
}
func (r *recInjector) released() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.releases
}
func (r *recInjector) Close() {}
func (r *recInjector) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func freeAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func setup(t *testing.T, ctx context.Context, forceRelay bool, loss float64) (*host.Host, *recInjector, string) {
	h, inj, base, _ := setupWithCoord(t, ctx, forceRelay, loss)
	return h, inj, base
}

// newClient starts another client node and returns its UI base URL.
func newClient(t *testing.T, ctx context.Context, coordURL, name string) string {
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: coordURL, AuthKey: "k", Name: name, StateDir: t.TempDir(), Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, t.Logf).Handler())
	t.Cleanup(ts.Close)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if p, ok := cn.FindPeer("desk"); ok && p.Online {
			return ts.URL
		}
		if time.Now().After(deadline) {
			t.Fatal("host never showed up")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func setupWithCoord(t *testing.T, ctx context.Context, forceRelay bool, loss float64) (*host.Host, *recInjector, string, string) {
	addr := freeAddr(t)
	srv := coord.NewServer("k", "")
	srv.Logf = t.Logf
	go srv.ListenAndServe(ctx, addr, "", "")
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	url := "http://" + addr
	hn, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "desk", StateDir: t.TempDir(), Host: true, ForceRelay: forceRelay, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	inj := &recInjector{}
	h, err := host.New(hn, host.Config{
		StateDir: t.TempDir(),
		FFmpeg:   host.FFmpegConfig{Capture: "test", Encoder: "libx264", GOP: 2 * time.Second},
		Audio:    "test",
		Injector: inj,
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	go h.Serve(ctx)
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "laptop", StateDir: t.TempDir(), ForceRelay: forceRelay, DebugLoss: loss, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, t.Logf).Handler())
	t.Cleanup(ts.Close)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if p, ok := cn.FindPeer("desk"); ok && p.Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host never showed up")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return h, inj, ts.URL, url
}

func runSession(t *testing.T, codec string, forceRelay bool, loss float64) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h, inj, base := setup(t, ctx, forceRelay, loss)

	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/api/session"
	ws, err := websocket.Dial(wsURL, "", base)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	sendJSON := func(v any) {
		b, _ := json.Marshal(v)
		websocket.Message.Send(ws, string(b))
	}
	sendJSON(map[string]any{"type": "connect", "host": "desk", "audio": true,
		"video": stream.VideoParams{Codec: codec, Width: 640, Height: 360, FPS: 30, BitrateKbps: 3000}})

	var videoFrames, keyframes, audioPkts int
	paired, started := false, false
	ws.SetReadDeadline(time.Now().Add(40 * time.Second))
	for videoFrames < 45 || (codec == "h264" && audioPkts < 20) {
		var msg []byte
		var raw any = &msg
		if err := websocket.Message.Receive(ws, raw); err != nil {
			t.Fatalf("receive: %v (frames=%d audio=%d)", err, videoFrames, audioPkts)
		}
		if len(msg) > 0 && msg[0] == '{' {
			var m map[string]any
			json.Unmarshal(msg, &m)
			switch m["type"] {
			case "pair_required":
				// Wrong PIN first, then the right one from the host.
				sendJSON(map[string]any{"type": "pin", "pin": "abcd"})
			case "pair_failed":
				pins := h.PendingPINs()
				if len(pins) != 1 {
					t.Fatalf("pending pins: %+v", pins)
				}
				sendJSON(map[string]any{"type": "pin", "pin": pins[0].PIN})
			case "paired":
				paired = true
			case "started":
				started = true
			case "error":
				t.Fatalf("error from client: %v", m["error"])
			case "stats":
				t.Logf("stats: %v", m)
			}
			continue
		}
		switch msg[0] {
		case stream.KindVideo:
			if videoFrames == 0 && msg[1]&stream.FlagKeyframe == 0 {
				t.Fatal("first frame is not a keyframe")
			}
			if msg[1]&stream.FlagKeyframe != 0 {
				keyframes++
			}
			data := msg[14:]
			switch codec {
			case "h264":
				if !(len(data) > 4 && data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1) {
					t.Fatal("not Annex B")
				}
			case "jpeg":
				if !(data[0] == 0xff && data[1] == 0xd8) {
					t.Fatal("not a JPEG")
				}
			}
			videoFrames++
			if videoFrames == 5 {
				// Send input: key A down/up, absolute move, click.
				ev := []byte{4, stream.InputKey, 0, 30, 1, 4, stream.InputKey, 0, 30, 0}
				ev = append(ev, 5, stream.InputMouseAbs)
				ev = binary.BigEndian.AppendUint16(ev, 32768)
				ev = binary.BigEndian.AppendUint16(ev, 100)
				ev = append(ev, 3, stream.InputMouseBtn, 0, 1)
				websocket.Message.Send(ws, ev)
			}
		case stream.KindAudio:
			audioPkts++
		}
	}
	if !paired || !started {
		t.Fatalf("paired=%v started=%v", paired, started)
	}
	deadline := time.Now().Add(3 * time.Second)
	for inj.count() < 4 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if inj.count() != 4 {
		t.Fatalf("host got %d input events, want 4", inj.count())
	}
	e := inj.events[2]
	if e.Type != stream.InputMouseAbs || e.X != 32768 || e.Y != 100 {
		t.Fatalf("bad abs event %+v", e)
	}
	t.Logf("%s: %d frames (%d keyframes), %d audio packets", codec, videoFrames, keyframes, audioPkts)
}

func needFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
}

func TestJPEGSession(t *testing.T)      { runSession(t, "jpeg", false, 0) }
func TestH264Session(t *testing.T)      { needFFmpeg(t); runSession(t, "h264", false, 0) }
func TestH264SessionRelay(t *testing.T) { needFFmpeg(t); runSession(t, "h264", true, 0) }

// 10% random loss on everything the client receives: FEC and keyframe
// requests have to keep the picture going.
func TestH264SessionLossy(t *testing.T) { needFFmpeg(t); runSession(t, "h264", false, 0.10) }

func dialSession(t *testing.T, base, codec string) (*websocket.Conn, func(any)) {
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(base, "http")+"/api/session", "", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	send := func(v any) {
		if b, ok := v.([]byte); ok {
			websocket.Message.Send(ws, b)
			return
		}
		b, _ := json.Marshal(v)
		websocket.Message.Send(ws, string(b))
	}
	send(map[string]any{"type": "connect", "host": "desk",
		"video": stream.VideoParams{Codec: codec, Width: 320, Height: 180, FPS: 15, BitrateKbps: 1000}})
	return ws, send
}

// next returns the next control message (JSON) and counts video frames.
func next(t *testing.T, ws *websocket.Conn, frames *int) (map[string]any, error) {
	for {
		var msg []byte
		if err := websocket.Message.Receive(ws, &msg); err != nil {
			return nil, err
		}
		if len(msg) > 0 && msg[0] == '{' {
			var m map[string]any
			json.Unmarshal(msg, &m)
			return m, nil
		}
		if len(msg) > 0 && msg[0] == stream.KindVideo {
			*frames++
			return map[string]any{"type": "frame"}, nil
		}
	}
}

// Unpairing a client ends its stream (and the page is told), and only the
// connection that was controlling the machine releases held input.
func TestUnpairEndsSessionAndInputOwnership(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h, inj, base, coordURL := setupWithCoord(t, ctx, false, 0)

	ws, send := dialSession(t, base, "jpeg")
	ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	frames := 0
	for frames < 3 {
		m, err := next(t, ws, &frames)
		if err != nil {
			t.Fatal(err)
		}
		switch m["type"] {
		case "pair_required":
			deadline := time.Now().Add(5 * time.Second)
			for len(h.PendingPINs()) == 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			send(map[string]any{"type": "pin", "pin": h.PendingPINs()[0].PIN})
		case "error", "pair_failed":
			t.Fatalf("%v", m)
		}
	}
	send([]byte{4, stream.InputKey, 0, 30, 1}) // hold A
	deadline := time.Now().Add(5 * time.Second)
	for inj.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	// Another device connects, is asked for a PIN and gives up: the held
	// key of the first client must stay held.
	other := newClient(t, ctx, coordURL, "phone")
	ws2, _ := dialSession(t, other, "jpeg")
	ws2.SetReadDeadline(time.Now().Add(15 * time.Second))
	f2 := 0
	for {
		m, err := next(t, ws2, &f2)
		if err != nil {
			t.Fatal(err)
		}
		if m["type"] == "pair_required" {
			break
		}
	}
	ws2.Close()
	time.Sleep(time.Second)
	if n := inj.released(); n != 0 {
		t.Fatalf("other client's disconnect released input (%d)", n)
	}

	// Unpair the streaming client: its session must end and say so.
	clients := h.Pairing().Clients()
	if len(clients) != 1 {
		t.Fatalf("paired clients: %+v", clients)
	}
	h.Unpair(clients[0].Key)
	gotError := false
	ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		m, err := next(t, ws, &frames)
		if err != nil {
			break // the WebSocket was closed: the page ends the session
		}
		if m["type"] == "error" {
			gotError = true
		}
	}
	if !gotError {
		t.Fatal("page was not told why the stream ended")
	}
	deadline = time.Now().Add(5 * time.Second)
	for inj.released() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if inj.released() != 1 {
		t.Fatalf("controlling client's input not released (%d)", inj.released())
	}
}
