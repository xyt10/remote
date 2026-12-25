// Package e2e runs a coordinator, a host and a client in one process and
// drives a whole session through the client's browser API.
package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// logf logs to the test until it ends. The mesh, host and client keep
// running background goroutines for a moment after a test returns, and
// t.Logf from them then would panic ("Log in goroutine after Test... has
// completed").
func logf(t *testing.T) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); done = true; mu.Unlock() })
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

// freeAddr finds a port that is free for TCP and for UDP: the coordinator
// uses both. Windows keeps whole ranges of either for itself.
func freeAddr(t *testing.T) string {
	t.Helper()
	var err error
	for range 200 {
		// Not from the system: Windows hands out ports in a row, which may
		// all be in such a range.
		addr := fmt.Sprintf("127.0.0.1:%d", 10000+rand.IntN(22000))
		var ln net.Listener
		if ln, err = net.Listen("tcp", addr); err != nil {
			continue
		}
		var pc net.PacketConn
		pc, err = net.ListenPacket("udp", addr)
		ln.Close()
		if err == nil {
			pc.Close()
			return addr
		}
	}
	t.Fatal(err)
	return ""
}

func setup(t *testing.T, ctx context.Context, forceRelay bool, loss float64) (*host.Host, *recInjector, string) {
	h, inj, base, _ := setupWithCoord(t, ctx, forceRelay, loss)
	return h, inj, base
}

// startClient starts another client node.
func startClient(t *testing.T, ctx context.Context, coordURL, name string) (*mesh.Node, string) {
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: coordURL, AuthKey: "k", Name: name, StateDir: t.TempDir(), Logf: logf(t)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, logf(t)).Handler())
	t.Cleanup(ts.Close)
	return cn, ts.URL
}

// newClient starts another client node and returns its UI base URL.
func newClient(t *testing.T, ctx context.Context, coordURL, name string) string {
	cn, base := startClient(t, ctx, coordURL, name)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if p, ok := cn.FindPeer("desk"); ok && p.Online {
			return base
		}
		if time.Now().After(deadline) {
			t.Fatal("host never showed up")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func setupWithCoord(t *testing.T, ctx context.Context, forceRelay bool, loss float64, opts ...func(*host.Config)) (*host.Host, *recInjector, string, string) {
	addr := freeAddr(t)
	srv := coord.NewServer("k", "")
	srv.Logf = logf(t)
	go func() {
		if err := srv.ListenAndServe(ctx, addr, "", ""); err != nil {
			srv.Logf("coord: %v", err)
		}
	}()
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	url := "http://" + addr
	hn, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "desk", StateDir: t.TempDir(), Host: true, ForceRelay: forceRelay, Logf: logf(t)})
	if err != nil {
		t.Fatal(err)
	}
	inj := &recInjector{}
	cfg := host.Config{
		StateDir: t.TempDir(),
		FFmpeg:   host.FFmpegConfig{Capture: "test", Encoder: "libx264", GOP: 2 * time.Second},
		Audio:    "test",
		Injector: inj,
		Logf:     logf(t),
		// Leave the machine's real clipboard alone (CI runners have one).
		NoClipboard: true,
	}
	for _, o := range opts {
		o(&cfg)
	}
	h, err := host.New(hn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	go h.Serve(ctx)
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "laptop", StateDir: t.TempDir(), ForceRelay: forceRelay, DebugLoss: loss, Logf: logf(t)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, logf(t)).Handler())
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

// pairAndStream pairs (if asked) and reads until a few frames arrived; it
// returns the JSON messages it saw.
func pairAndStream(t *testing.T, h *host.Host, ws *websocket.Conn, send func(any)) (hello map[string]any, seen []map[string]any) {
	t.Helper()
	ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	frames := 0
	for frames < 3 {
		m, err := next(t, ws, &frames)
		if err != nil {
			t.Fatal(err)
		}
		if m != nil {
			seen = append(seen, m)
		}
		switch m["type"] {
		case "hello":
			hello = m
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
	return hello, seen
}

type fakeClipboard struct {
	mu   sync.Mutex
	text string
	seq  uint64
}

func (f *fakeClipboard) Seq() uint64 { f.mu.Lock(); defer f.mu.Unlock(); return f.seq }
func (f *fakeClipboard) Read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.text, nil
}
func (f *fakeClipboard) Write(s string) error { f.set(s); return nil }
func (f *fakeClipboard) set(s string) {
	f.mu.Lock()
	f.text, f.seq = s, f.seq+1
	f.mu.Unlock()
}
func (f *fakeClipboard) get() string { s, _ := f.Read(); return s }

func TestClipboardSync(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cb := &fakeClipboard{seq: 1, text: "from host\r\nline 2"}
	h, _, base, _ := setupWithCoord(t, ctx, false, 0, func(c *host.Config) { c.Clipboard, c.NoClipboard = cb, false })
	ws, send := dialSession(t, base, "jpeg")
	hello, seen := pairAndStream(t, h, ws, send)
	if fs, _ := hello["features"].([]any); !slices.Contains(fs, any("clipboard")) {
		t.Fatalf("hello features: %v", hello["features"])
	}

	waitClip := func(want string) {
		t.Helper()
		for i, m := range seen {
			if m["type"] == "clipboard" {
				seen = seen[i+1:]
				if m["text"] != want {
					t.Fatalf("clipboard = %q, want %q", m["text"], want)
				}
				return
			}
		}
		seen = nil
		frames := 0
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		for {
			m, err := next(t, ws, &frames)
			if err != nil {
				t.Fatalf("waiting for clipboard %q: %v", want, err)
			}
			if m["type"] == "clipboard" {
				if m["text"] != want {
					t.Fatalf("clipboard = %q, want %q", m["text"], want)
				}
				return
			}
		}
	}
	// The host's clipboard is sent when streaming starts, with LF newlines.
	waitClip("from host\nline 2")

	// Client -> host.
	send(map[string]any{"type": "clipboard", "text": "from client ✓"})
	deadline := time.Now().Add(5 * time.Second)
	for cb.get() != "from client ✓" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := cb.get(); got != "from client ✓" {
		t.Fatalf("host clipboard = %q", got)
	}

	// Host -> client again; the client's own text must not echo back first.
	cb.set("copied on host")
	waitClip("copied on host")
}

func TestFileTransfer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	h, _, base, _ := setupWithCoord(t, ctx, false, 0, func(c *host.Config) { c.FilesDir = dir })

	var peers struct{ Token string }
	getJSON := func(u string, v any) int {
		t.Helper()
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("X-Remote-Token", peers.Token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(v)
		return r.StatusCode
	}
	getJSON(base+"/api/peers", &peers)
	if peers.Token == "" {
		t.Fatal("no token in /api/peers")
	}

	// Without the token, nothing.
	if r, err := http.Get(base + "/api/files/list?host=desk"); err != nil || r.StatusCode != http.StatusForbidden {
		t.Fatalf("list without token: %v %v", r.StatusCode, err)
	}
	// Not paired yet: the host refuses.
	var res map[string]any
	if code := getJSON(base+"/api/files/list?host=desk&path="+url.QueryEscape(dir), &res); code != http.StatusBadGateway {
		t.Fatalf("unpaired list: %d %v", code, res)
	}

	ws, send := dialSession(t, base, "jpeg")
	pairAndStream(t, h, ws, send)

	data := bytes.Repeat([]byte("0123456789abcdef"), 300_000) // 4.8 MB
	upload := func(name string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", base+"/api/files/put?host=desk&name="+url.QueryEscape(name), bytes.NewReader(data))
		req.Header.Set("X-Remote-Token", peers.Token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		json.NewDecoder(r.Body).Decode(&out)
		if r.StatusCode != 200 {
			t.Fatalf("upload: %d %v", r.StatusCode, out)
		}
		return out
	}
	up := upload("../evil/report.bin")
	if want := filepath.Join(dir, "report.bin"); up["path"] != want {
		t.Fatalf("uploaded to %v, want %v", up["path"], want)
	}
	up2 := upload("report.bin")
	if want := filepath.Join(dir, "report (2).bin"); up2["path"] != want {
		t.Fatalf("second upload to %v, want %v", up2["path"], want)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "report.bin")); !bytes.Equal(got, data) {
		t.Fatalf("uploaded file differs (%d bytes)", len(got))
	}

	var list struct {
		Path    string
		Entries []stream.FileEntry
	}
	if code := getJSON(base+"/api/files/list?host=desk&path="+url.QueryEscape(dir), &list); code != 200 {
		t.Fatalf("list: %d", code)
	}
	if list.Path != dir || len(list.Entries) != 2 || list.Entries[0].Name != "report (2).bin" || list.Entries[0].Size != int64(len(data)) {
		t.Fatalf("list: %+v", list)
	}

	r, err := http.Get(base + "/api/files/get?host=desk&token=" + peers.Token + "&path=" + url.QueryEscape(dir) + "&name=report.bin")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !bytes.Equal(got, data) {
		t.Fatalf("download: %d, %d bytes", r.StatusCode, len(got))
	}
	if cd := r.Header.Get("Content-Disposition"); !strings.Contains(cd, "report.bin") {
		t.Fatalf("Content-Disposition %q", cd)
	}

	// A page on another site cannot use the endpoints even with the token.
	req, _ := http.NewRequest("GET", base+"/api/files/list?host=desk&token="+peers.Token, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site list: %v %v", r.StatusCode, err)
	}
}

// Switching displays restarts the stream on the same connection; frames
// must keep coming at once (frame ids continue, so the client does not drop
// the new stream's frames as old ones).
func TestRestartStreamMidSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h, _, base, _ := setupWithCoord(t, ctx, false, 0)
	ws, send := dialSession(t, base, "jpeg")
	pairAndStream(t, h, ws, send)
	frames := 0
	ws.SetReadDeadline(time.Now().Add(20 * time.Second))
	for frames < 45 { // ~3 s of the test pattern
		if _, err := next(t, ws, &frames); err != nil {
			t.Fatal(err)
		}
	}
	send(map[string]any{"type": "display", "display": 1})
	for {
		m, err := next(t, ws, &frames)
		if err != nil {
			t.Fatal(err)
		}
		if m["type"] == "started" {
			break
		}
	}
	frames = 0
	ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	for frames < 5 {
		if _, err := next(t, ws, &frames); err != nil {
			t.Fatalf("restarted stream: %d frames in 2 s: %v", frames, err)
		}
	}
}

// The network may be gone for some seconds while the user moves the mouse. The
// session goes on after that, and nothing is lost.
func TestInputSurvivesPause(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h, inj, _, url := setupWithCoord(t, ctx, false, 0)
	var gone atomic.Bool
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "tablet", StateDir: t.TempDir(), DebugDrop: gone.Load, Logf: logf(t)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, logf(t)).Handler())
	t.Cleanup(ts.Close)
	if !within(10*time.Second, func() bool { p, ok := cn.FindPeer("desk"); return ok && p.Online }) {
		t.Fatal("host never showed up")
	}
	ws, send := dialSession(t, ts.URL, "jpeg")
	pairAndStream(t, h, ws, send)

	const moves = 40000
	go func() {
		move := []byte{5, stream.InputMouseRel, 0, 1, 0, 1}
		for range moves / 100 {
			send(bytes.Repeat(move, 100))
		}
	}()
	gone.Store(true)
	time.AfterFunc(5*time.Second, func() { gone.Store(false) })
	ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	frames := 0
	for inj.count() < moves {
		m, err := next(t, ws, &frames)
		if err != nil {
			t.Fatal(err)
		}
		if m["type"] == "error" {
			t.Fatalf("the session ended: %v, %d of %d moves arrived", m["error"], inj.count(), moves)
		}
	}
}
