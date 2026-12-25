// Package client is the viewer, the role Moonlight plays. It connects to a
// host, reassembles the FEC protected video and hands the frames over
// (Session). The app (internal/app) uses it directly; a local web page is the
// other way to see a host, for computers that cannot show the app.
package client

import (
	"context"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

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

// handleSession connects a page to a Session.
func (c *Client) handleSession(ws *websocket.Conn) {
	ws.PayloadType = websocket.BinaryFrame
	ctx, cancel := context.WithCancel(ws.Request().Context())
	out := &wsOut{ws: ws, ch: make(chan any, 256), done: make(chan struct{})}
	go out.run(ctx)
	defer func() {
		cancel()
		<-out.done // let the last messages out before the socket closes
	}()

	// First message: which host and what settings.
	var first []byte
	if err := websocket.Message.Receive(ws, &first); err != nil {
		return
	}
	var req browserMsg
	if err := json.Unmarshal(first, &req); err != nil || req.Type != "connect" || req.Video == nil {
		out.json(map[string]any{"type": "error", "error": "expected a connect message"})
		return
	}
	h := Handler{
		Event: func(e Event) { out.json(e.page(req.Display)) },
		Frame: func(f Frame) bool {
			msg := make([]byte, 14, 14+len(f.Data))
			msg[0] = stream.KindVideo
			if f.Key {
				msg[1] = stream.FlagKeyframe
			}
			binary.BigEndian.PutUint32(msg[2:], f.ID)
			binary.BigEndian.PutUint64(msg[6:], uint64(f.PTS))
			return out.binary(append(msg, f.Data...))
		},
		Audio: func(f *stream.Frame) { out.binary(stream.EncodeAudio(f)) },
	}
	if req.PCM {
		h.Audio = nil
		h.PCM = func(pts int64, pcm []float32) {
			b := make([]byte, 0, 4*len(pcm))
			for _, v := range pcm {
				b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
			}
			out.binary(stream.EncodeAudio(&stream.Frame{PTS: pts, Data: b}))
		}
	}
	s := c.Open(ctx, Options{Host: req.Host, Video: *req.Video, Audio: req.Audio, Display: req.Display}, h)
	go func() { <-s.Done(); cancel() }()
	defer s.Close()

	// Browser -> host: input events (binary) and commands (JSON).
	for {
		var b []byte
		if err := websocket.Message.Receive(ws, &b); err != nil {
			return
		}
		if len(b) == 0 {
			continue
		}
		if b[0] != '{' {
			// Each message is one or more length prefixed input events,
			// already in wire format.
			if validInput(b) {
				s.input(b)
			}
			continue
		}
		var m browserMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		switch m.Type {
		case "pin":
			s.PIN(m.PIN)
		case "repin":
			s.NewPIN()
		case "idr":
			s.RequestKeyframe()
		case "stop":
			return
		case "clipboard":
			s.Clipboard(m.Text)
		case "action":
			s.Action(m.Action)
		case "display":
			s.SetDisplay(m.Display)
		}
	}
}

// page is the event as the page wants it.
func (e Event) page(display int) map[string]any {
	m := map[string]any{"type": string(e.Kind)}
	switch e.Kind {
	case EventHello:
		h := e.Hello
		m["host"], m["paired"], m["codecs"], m["screen"] = h.Name, h.Paired, h.Codecs, h.Screen
		m["displays"], m["features"], m["display"] = h.Displays, h.Features, display
	case EventError, EventPairFailed:
		m["error"] = e.Error
	case EventStarted:
		m["video"], m["audio"] = e.Video, e.Audio
	case EventClipboard:
		m["text"] = e.Text
	case EventNotice:
		m["notice"] = e.Notice
	case EventStats:
		st := e.Stats
		path := "relay"
		if st.Path.Direct {
			path = "direct " + st.Path.Endpoint
		}
		m["fps"], m["kbps"], m["lost"], m["skipped"] = st.FPS, st.Kbps, st.Lost, st.Skipped
		m["recovered"], m["rtt_ms"], m["path"] = st.Recovered, float64(st.RTT.Microseconds())/1000, path
	}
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
