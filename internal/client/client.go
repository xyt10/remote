// Package client is the viewer, the role Moonlight plays. It joins the mesh,
// connects to a host, reassembles the FEC protected video, and hands frames
// to a local web page that decodes them with WebCodecs (hardware decoding in
// the browser) and sends keyboard, mouse and gamepad input back.
package client

import (
	"context"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"golang.org/x/net/websocket"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
	"github.com/xyt10/remote/internal/ui"
)

//go:embed web
var webFS embed.FS

// Client serves the local UI.
type Client struct {
	node  *mesh.Node
	logf  func(string, ...any)
	token string // guards the file transfer endpoints
}

// New creates a client on a running mesh node.
func New(node *mesh.Node, logf func(string, ...any)) *Client {
	return &Client{node: node, logf: logf, token: newToken()}
}

// Handler returns the local web UI and API.
func (c *Client) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	mux.Handle("/ui/", ui.Handler())
	mux.HandleFunc("/api/peers", c.handlePeers)
	mux.HandleFunc("/api/wake", c.handleWake)
	mux.HandleFunc("/api/files/list", c.handleFileList)
	mux.HandleFunc("/api/files/get", c.handleFileGet)
	mux.HandleFunc("/api/files/put", c.handleFilePut)
	mux.Handle("/api/session", websocket.Server{Handshake: checkOrigin, Handler: c.handleSession})
	return guard(mux)
}

// guard only allows loopback host names (DNS rebinding protection).
func guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

// checkOrigin stops other web sites from opening a session through the
// local UI.
func checkOrigin(cfg *websocket.Config, r *http.Request) error {
	o := r.Header.Get("Origin")
	if o == "" || strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://") != r.Host {
		return errors.New("cross-origin websocket rejected")
	}
	return nil
}

type peerJSON struct {
	coord.Node
	Path mesh.PathInfo `json:"path"`
}

func (c *Client) handlePeers(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Self  coord.Node `json:"self"`
		Peers []peerJSON `json:"peers"`
		Token string     `json:"token"` // for the file endpoints
	}
	out.Self = c.node.Self()
	out.Token = c.token
	for _, p := range c.node.Peers() {
		out.Peers = append(out.Peers, peerJSON{Node: p, Path: c.node.Path(p.Key)})
	}
	sort.SliceStable(out.Peers, func(i, j int) bool {
		a, b := out.Peers[i], out.Peers[j]
		if a.Host != b.Host {
			return a.Host
		}
		if a.Online != b.Online {
			return a.Online
		}
		return a.Name < b.Name
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// handleWake wakes a host that is asleep or switched off.
func (c *Client) handleWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !c.allowed(w, r) {
		return
	}
	peer, ok := c.node.FindPeer(r.URL.Query().Get("host"))
	if !ok {
		http.Error(w, "unknown host", http.StatusNotFound)
		return
	}
	res, err := c.node.Wake(r.Context(), peer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	c.logf("client: waking %s: %+v", peer.Name, res)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		mesh.WakeResult
		Reached bool `json:"reached"`
	}{res, res.Reached()})
}

// ---- session bridge ----

// wsOut serializes writes to the browser. Video frames are dropped (and a
// keyframe requested) if the browser cannot keep up.
type wsOut struct {
	ws   *websocket.Conn
	ch   chan any
	done chan struct{}
}

func (o *wsOut) json(v any) {
	b, _ := json.Marshal(v)
	select {
	case o.ch <- string(b):
	default:
	}
}

func (o *wsOut) binary(b []byte) bool {
	select {
	case o.ch <- b:
		return true
	default:
		return false
	}
}

// run writes queued messages until ctx ends. Then it sends what is still
// queued (typically the error that ended the session) and closes the
// WebSocket, so the page notices and handleSession stops reading.
func (o *wsOut) run(ctx context.Context) {
	defer close(o.done)
	defer o.ws.Close()
	send := func(v any) bool {
		o.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return websocket.Message.Send(o.ws, v) == nil
	}
	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case v := <-o.ch:
					if _, video := v.([]byte); !video && !send(v) {
						return
					}
				default:
					return
				}
			}
		case v := <-o.ch:
			if !send(v) {
				return
			}
		}
	}
}

type browserMsg struct {
	Type    string              `json:"type"`
	Host    string              `json:"host"`
	PIN     string              `json:"pin"`
	Video   *stream.VideoParams `json:"video"`
	Audio   bool                `json:"audio"`
	PCM     bool                `json:"pcm"` // the page cannot decode Opus
	Display int                 `json:"display"`
	Text    string              `json:"text"`
	Action  string              `json:"action"`
}

func (c *Client) handleSession(ws *websocket.Conn) {
	ws.PayloadType = websocket.BinaryFrame
	ctx, cancel := context.WithCancel(ws.Request().Context())
	out := &wsOut{ws: ws, ch: make(chan any, 256), done: make(chan struct{})}
	go out.run(ctx)
	defer func() {
		cancel()
		<-out.done // let the last messages out before the socket closes
	}()
	fail := func(err error) {
		out.json(map[string]any{"type": "error", "error": err.Error()})
	}

	// First message: which host and what settings.
	var first []byte
	if err := websocket.Message.Receive(ws, &first); err != nil {
		return
	}
	var req browserMsg
	if err := json.Unmarshal(first, &req); err != nil || req.Type != "connect" || req.Video == nil {
		fail(errors.New("expected a connect message"))
		return
	}
	peer, ok := c.node.FindPeer(req.Host)
	if !ok {
		fail(errors.New("unknown host " + req.Host))
		return
	}
	out.json(map[string]any{"type": "status", "status": "connecting"})
	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	qc, err := c.node.Dial(dctx, peer.Key, stream.ALPN)
	dcancel()
	if err != nil {
		fail(errors.New("cannot reach host: " + err.Error()))
		return
	}
	defer qc.CloseWithError(0, "bye")
	ctrl, err := qc.OpenStreamSync(ctx)
	if err != nil {
		fail(err)
		return
	}
	var ctrlMu sync.Mutex
	send := func(m *stream.Msg) error {
		ctrlMu.Lock()
		defer ctrlMu.Unlock()
		return stream.WriteMsg(ctrl, m)
	}
	if err := send(&stream.Msg{Type: stream.MsgHello, Name: c.node.Self().Name, Version: stream.Version}); err != nil {
		fail(err)
		return
	}
	hello, err := stream.ReadMsg(ctrl)
	if err != nil || hello.Type != stream.MsgHello {
		fail(errors.New("bad hello from host"))
		return
	}
	out.json(map[string]any{"type": "hello", "host": hello.Name, "paired": hello.Paired, "codecs": hello.Codecs, "screen": hello.Screen,
		"displays": hello.Displays, "features": hello.Features, "display": req.Display})

	// Pairing.
	if !hello.Paired {
		send(&stream.Msg{Type: stream.MsgPairStart})
		out.json(map[string]any{"type": "pair_required"})
		for {
			var b []byte
			if err := websocket.Message.Receive(ws, &b); err != nil {
				return
			}
			var m browserMsg
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			switch m.Type {
			case "pin":
				send(&stream.Msg{Type: stream.MsgPairPin, Proof: stream.PairProof(strings.TrimSpace(m.PIN), c.node.Key(), peer.Key)})
			case "repin":
				send(&stream.Msg{Type: stream.MsgPairStart})
				continue
			default:
				continue
			}
			res, err := stream.ReadMsg(ctrl)
			if err != nil {
				fail(err)
				return
			}
			if res.Type == stream.MsgPairResult && res.OK {
				out.json(map[string]any{"type": "paired"})
				break
			}
			out.json(map[string]any{"type": "pair_failed", "error": res.Error})
		}
	}

	// Start streaming.
	if err := send(&stream.Msg{Type: stream.MsgStart, Video: req.Video, Audio: req.Audio, Display: req.Display}); err != nil {
		fail(err)
		return
	}
	input, err := qc.OpenUniStreamSync(ctx)
	if err != nil {
		fail(err)
		return
	}

	st := &sessionStats{}
	var needKey sync.Mutex
	waitingKey := true
	// The first frame is a keyframe; only ask again if it is overdue.
	lastIDR := time.Now().Add(2 * time.Second)
	requestKey := func() {
		needKey.Lock()
		waitingKey = true
		now := time.Now()
		doSend := now.Sub(lastIDR) > 300*time.Millisecond
		if doSend {
			lastIDR = now
		}
		needKey.Unlock()
		if doSend {
			send(&stream.Msg{Type: stream.MsgIDR})
		}
	}

	// Control messages from the host.
	go func() {
		defer cancel()
		for {
			m, err := stream.ReadMsg(ctrl)
			if err != nil {
				// Closing it here is the usual end, not a loss.
				var closed *quic.ApplicationError
				if ctx.Err() == nil && !(errors.As(err, &closed) && !closed.Remote) {
					c.logf("client: connection to %s lost: %v", hello.Name, err)
				}
				out.json(map[string]any{"type": "error", "error": "connection to host lost"})
				return
			}
			switch m.Type {
			case stream.MsgStarted:
				out.json(map[string]any{"type": "started", "video": m.Video, "audio": m.Audio})
			case stream.MsgPong:
				st.setRTT(time.Since(time.Unix(0, m.T)))
			case stream.MsgClipboard:
				out.json(map[string]any{"type": "clipboard", "text": m.Text})
			case stream.MsgNotice:
				out.json(map[string]any{"type": "notice", "notice": m.Action})
			case stream.MsgError:
				out.json(map[string]any{"type": "error", "error": m.Error})
				if m.Error == "another client started streaming" {
					return
				}
			}
		}
	}()

	var opus *opusDecoder
	if req.Audio && req.PCM {
		if opus, err = newOpusDecoder(); err != nil {
			c.logf("client: no sound: %v", err)
		}
	}

	// Datagrams: video and audio.
	ra := &stream.Reassembler{}
	deliver := func(res stream.Result) {
		if res.Lost > 0 {
			st.addLost(res.Lost)
			requestKey()
		}
		for _, f := range res.Frames {
			key := f.Flags&stream.FlagKeyframe != 0
			needKey.Lock()
			if waitingKey && !key {
				needKey.Unlock()
				st.addSkipped(1)
				continue
			}
			if key {
				waitingKey = false
			}
			needKey.Unlock()
			msg := make([]byte, 14+len(f.Data))
			msg[0] = stream.KindVideo
			msg[1] = f.Flags
			binary.BigEndian.PutUint32(msg[2:], f.ID)
			binary.BigEndian.PutUint64(msg[6:], uint64(f.PTS))
			copy(msg[14:], f.Data)
			if !out.binary(msg) {
				requestKey()
				continue
			}
			st.addFrame(len(f.Data))
		}
	}
	go func() {
		if opus != nil {
			defer opus.close()
		}
		// No cancel here: when the connection dies, the control reader
		// reports it to the page and ends the session.
		for {
			pkt, err := qc.ReceiveDatagram(ctx)
			if err != nil {
				return
			}
			switch {
			case len(pkt) > 0 && pkt[0] == stream.KindVideo:
				deliver(ra.Add(pkt, time.Now()))
			case len(pkt) > 0 && pkt[0] == stream.KindAudio:
				if req.PCM {
					if opus == nil {
						continue
					}
					pcm, err := opus.decode(pkt[min(14, len(pkt)):])
					if err != nil || len(pcm) == 0 {
						continue
					}
					pkt = append(pkt[:14:14], pcm...)
				}
				out.binary(pkt)
			}
		}
	}()

	// Timers: FEC timeouts, pings and stats.
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				deliver(ra.Tick(now))
				// Keep asking while we wait: the request or the keyframe
				// itself may have been lost.
				needKey.Lock()
				again := waitingKey && now.Sub(lastIDR) > time.Second
				needKey.Unlock()
				if again {
					requestKey()
				}
				n++
				if n%50 == 0 {
					send(&stream.Msg{Type: stream.MsgPing, T: time.Now().UnixNano()})
					rs := ra.Stats()
					out.json(st.snapshot(rs, c.node.Path(peer.Key)))
				}
			}
		}
	}()

	// Browser -> host: input events (binary) and commands (JSON).
	for {
		var b []byte
		if err := websocket.Message.Receive(ws, &b); err != nil {
			return
		}
		if len(b) == 0 {
			continue
		}
		if b[0] == '{' {
			var m browserMsg
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			switch m.Type {
			case "idr":
				requestKey()
			case "stop":
				send(&stream.Msg{Type: stream.MsgStop})
				return
			case "clipboard":
				if len(m.Text) <= stream.MaxClipboard {
					send(&stream.Msg{Type: stream.MsgClipboard, Text: m.Text})
				}
			case "action":
				send(&stream.Msg{Type: stream.MsgAction, Action: m.Action})
			case "display":
				// Restart the stream on another monitor; the new stream
				// starts with a keyframe, deltas before it are useless.
				req.Display = m.Display
				needKey.Lock()
				waitingKey = true
				lastIDR = time.Now().Add(2 * time.Second)
				needKey.Unlock()
				send(&stream.Msg{Type: stream.MsgStart, Video: req.Video, Audio: req.Audio, Display: req.Display})
			}
			continue
		}
		// Each browser message is one or more length prefixed input events,
		// already in wire format.
		if !validInput(b) {
			continue
		}
		// This waits while the network is gone. QUIC ends it when the
		// connection does not come back (mesh.QUICConfig).
		if _, err := input.Write(b); err != nil {
			c.logf("client: connection to %s lost while sending input: %v", hello.Name, err)
			out.json(map[string]any{"type": "error", "error": "connection to host lost"})
			return
		}
	}
}

type sessionStats struct {
	mu       sync.Mutex
	frames   int
	bytes    int
	lost     int
	skipped  int
	rtt      time.Duration
	lastSnap time.Time
	lastRS   stream.ReassemblerStats
}

func (s *sessionStats) addFrame(n int) {
	s.mu.Lock()
	s.frames++
	s.bytes += n
	s.mu.Unlock()
}
func (s *sessionStats) addLost(n int)    { s.mu.Lock(); s.lost += n; s.mu.Unlock() }
func (s *sessionStats) addSkipped(n int) { s.mu.Lock(); s.skipped += n; s.mu.Unlock() }
func (s *sessionStats) setRTT(d time.Duration) {
	s.mu.Lock()
	s.rtt = d
	s.mu.Unlock()
}

func (s *sessionStats) snapshot(rs stream.ReassemblerStats, path mesh.PathInfo) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	dt := now.Sub(s.lastSnap).Seconds()
	if s.lastSnap.IsZero() || dt <= 0 {
		dt = 1
	}
	pathStr := "relay"
	if path.Direct {
		pathStr = "direct " + path.Endpoint
	}
	m := map[string]any{
		"type":      "stats",
		"fps":       float64(s.frames) / dt,
		"kbps":      float64(s.bytes) * 8 / 1000 / dt,
		"lost":      s.lost,
		"skipped":   s.skipped,
		"recovered": rs.Recovered - s.lastRS.Recovered,
		"rtt_ms":    float64(s.rtt.Microseconds()) / 1000,
		"path":      pathStr,
	}
	s.frames, s.bytes, s.lost, s.skipped = 0, 0, 0, 0
	s.lastSnap, s.lastRS = now, rs
	return m
}

func validInput(b []byte) bool {
	for len(b) > 0 {
		n := int(b[0])
		if len(b) < 1+n {
			return false
		}
		if _, err := stream.ParseInput(b[1 : 1+n]); err != nil {
			return false
		}
		b = b[1+n:]
	}
	return true
}
