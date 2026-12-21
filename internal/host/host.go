// Package host is the streaming server, the role Sunshine plays: it accepts
// connections from paired clients over the mesh, captures and encodes the
// screen (and audio), sends it as FEC protected datagrams and injects the
// client's keyboard, mouse and gamepad input.
package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
)

// Config configures a Host.
type Config struct {
	StateDir   string
	FFmpeg     FFmpegConfig
	Audio      string // "auto", "off", "test" or ffmpeg input args
	FECPercent int
	MaxFPS     int
	MaxKbps    int
	NoInput    bool
	// PointerRegion: see InjectorOptions.
	PointerRegion string
	Injector      Injector // overrides the platform injector (tests)
	Logf          func(string, ...any)
}

// Host serves streams.
type Host struct {
	cfg     Config
	node    *mesh.Node
	pairing *Pairing
	input   Injector
	hasFF   bool

	mu     sync.Mutex
	active *session
	status atomic.Value // string
}

// New creates a host on a running mesh node.
func New(node *mesh.Node, cfg Config) (*Host, error) {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	cfg.FFmpeg.Logf = cfg.Logf
	if cfg.FECPercent <= 0 {
		cfg.FECPercent = 20
	}
	if cfg.MaxFPS <= 0 {
		cfg.MaxFPS = 120
	}
	if cfg.MaxKbps <= 0 {
		cfg.MaxKbps = 150_000
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	p, err := loadPairing(filepath.Join(cfg.StateDir, "paired.json"))
	if err != nil {
		return nil, err
	}
	h := &Host{cfg: cfg, node: node, pairing: p}
	if cfg.FFmpeg.Path == "" {
		cfg.FFmpeg.Path = "ffmpeg"
	}
	if path, err := exec.LookPath(cfg.FFmpeg.Path); err == nil {
		h.hasFF = true
		h.cfg.FFmpeg.Path = path
		if cfg.FFmpeg.Encoder == "" || cfg.FFmpeg.Encoder == "auto" {
			h.cfg.FFmpeg.Encoder = DetectEncoder(path)
		}
		cfg.Logf("host: ffmpeg found, H.264 encoder: %s", h.cfg.FFmpeg.Encoder)
	} else {
		cfg.Logf("host: ffmpeg not found, only the JPEG fallback codec is available")
	}
	if cfg.Injector != nil {
		h.input = cfg.Injector
	} else if cfg.NoInput {
		h.input = nopInjector{}
	} else {
		h.input = newInjector(InjectorOptions{Logf: cfg.Logf, PointerRegion: cfg.PointerRegion})
	}
	p.notify = func(pp *PendingPIN) {
		cfg.Logf("host: ==== pairing request from %q: PIN %s (valid 2 minutes) ====", pp.Name, pp.PIN)
	}
	h.status.Store("idle")
	return h, nil
}

// PendingPINs lists PINs waiting to be entered on a client.
func (h *Host) PendingPINs() []PendingPIN { return h.pairing.Pending() }

// Pairing returns the pairing store.
func (h *Host) Pairing() *Pairing { return h.pairing }

// Status describes what the host is doing.
func (h *Host) Status() string { return h.status.Load().(string) }

// Serve accepts connections until ctx is done.
func (h *Host) Serve(ctx context.Context) error {
	ln, err := h.node.Listen(stream.ALPN)
	if err != nil {
		return err
	}
	defer ln.Close()
	defer h.input.Close()
	go func() { <-ctx.Done(); ln.Close() }()
	h.cfg.Logf("host: ready, waiting for clients")
	for {
		c, err := ln.Accept(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go h.serveConn(ctx, c)
	}
}

func (h *Host) codecs() []string {
	if h.hasFF {
		return []string{"h264", "jpeg"}
	}
	return []string{"jpeg"}
}

type ctrlWriter struct {
	mu sync.Mutex
	s  *quic.Stream
}

func (w *ctrlWriter) send(m *stream.Msg) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return stream.WriteMsg(w.s, m)
}

func (h *Host) serveConn(ctx context.Context, c *quic.Conn) {
	defer c.CloseWithError(0, "bye")
	peer, err := mesh.RemoteKey(c)
	if err != nil {
		h.cfg.Logf("host: rejecting connection: %v", err)
		return
	}
	info, _ := h.node.Peer(peer)
	name := info.Name
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	s, err := c.AcceptStream(actx)
	cancel()
	if err != nil {
		return
	}
	ctrl := &ctrlWriter{s: s}
	hello, err := stream.ReadMsg(s)
	if err != nil || hello.Type != stream.MsgHello {
		return
	}
	h.cfg.Logf("host: %s (%s) connected, path %+v", name, peer.Short(), h.node.Path(peer))
	reply := &stream.Msg{Type: stream.MsgHello, Name: h.node.Self().Name, Version: stream.Version, Paired: h.pairing.IsPaired(peer), Codecs: h.codecs()}
	if w, hh := screenSize(); w > 0 {
		reply.Screen = &stream.Size{W: w, H: hh}
	}
	if err := ctrl.send(reply); err != nil {
		return
	}

	go h.serveInput(ctx, c, peer)

	var sess *session
	defer func() {
		if sess != nil {
			h.stopSession(sess)
		}
	}()
	for {
		m, err := stream.ReadMsg(s)
		if err != nil {
			h.cfg.Logf("host: %s disconnected", name)
			return
		}
		switch m.Type {
		case stream.MsgPairStart:
			h.pairing.Start(peer, name)
		case stream.MsgPairPin:
			err := h.pairing.Finish(peer, h.node.Key(), m.Proof)
			res := &stream.Msg{Type: stream.MsgPairResult, OK: err == nil}
			if err != nil {
				res.Error = err.Error()
			} else {
				h.cfg.Logf("host: paired with %s", name)
			}
			ctrl.send(res)
		case stream.MsgStart:
			if !h.pairing.IsPaired(peer) {
				ctrl.send(&stream.Msg{Type: stream.MsgError, Error: "not paired"})
				continue
			}
			if sess != nil {
				h.stopSession(sess)
			}
			sess, err = h.startSession(c, ctrl, name, m)
			if err != nil {
				ctrl.send(&stream.Msg{Type: stream.MsgError, Error: err.Error()})
				continue
			}
		case stream.MsgStop:
			if sess != nil {
				h.stopSession(sess)
				sess = nil
			}
		case stream.MsgIDR:
			if sess != nil {
				sess.video.RequestKeyframe()
			}
		case stream.MsgPing:
			ctrl.send(&stream.Msg{Type: stream.MsgPong, T: m.T})
		}
	}
}

func (h *Host) serveInput(ctx context.Context, c *quic.Conn, peer key.Public) {
	defer h.input.ReleaseAll()
	for {
		rs, err := c.AcceptUniStream(ctx)
		if err != nil {
			return
		}
		for {
			e, err := stream.ReadInput(rs)
			if errors.Is(err, stream.ErrBadInput) {
				continue
			}
			if err != nil {
				break
			}
			if h.pairing.IsPaired(peer) {
				h.input.Inject(e)
			}
		}
	}
}

// ---- streaming session ----

type session struct {
	name   string
	conn   *quic.Conn
	ctrl   *ctrlWriter
	video  VideoSource
	audio  AudioSource
	cancel context.CancelFunc
	done   chan struct{}
}

func (h *Host) startSession(c *quic.Conn, ctrl *ctrlWriter, name string, m *stream.Msg) (*session, error) {
	if m.Video == nil {
		return nil, errors.New("missing video parameters")
	}
	p := *m.Video
	p.FPS = min(max(p.FPS, 1), h.cfg.MaxFPS)
	p.BitrateKbps = min(max(p.BitrateKbps, 500), h.cfg.MaxKbps)
	var video VideoSource
	var err error
	switch p.Codec {
	case "h264":
		if !h.hasFF {
			return nil, errors.New("h264 needs ffmpeg on the host; use the jpeg codec")
		}
		video, err = startFFmpegVideo(h.cfg.FFmpeg, p)
	case "jpeg":
		video = startJPEGVideo(p, h.cfg.FFmpeg.Capture == "test", h.cfg.Logf)
	default:
		return nil, fmt.Errorf("unsupported codec %q", p.Codec)
	}
	if err != nil {
		return nil, err
	}
	var audio AudioSource
	if m.Audio && h.hasFF {
		if in, err := resolveAudio(h.cfg.FFmpeg.Path, h.cfg.Audio, h.cfg.Logf); err != nil {
			h.cfg.Logf("host: audio unavailable: %v", err)
		} else if in != nil {
			audio = startFFmpegAudio(h.cfg.FFmpeg.Path, in, h.cfg.Logf)
		}
	}
	ctx, cancel := context.WithCancel(c.Context())
	s := &session{name: name, conn: c, ctrl: ctrl, video: video, audio: audio, cancel: cancel, done: make(chan struct{})}

	h.mu.Lock()
	old := h.active
	h.active = s
	h.mu.Unlock()
	if old != nil {
		// One stream at a time: a new viewer takes over the screen.
		old.ctrl.send(&stream.Msg{Type: stream.MsgError, Error: "another client started streaming"})
		h.stopSession(old)
	}

	ctrl.send(&stream.Msg{Type: stream.MsgStarted, Video: &p, Audio: audio != nil})
	h.status.Store(fmt.Sprintf("streaming to %s (%s %dfps %dkbps)", name, p.Codec, p.FPS, p.BitrateKbps))
	h.cfg.Logf("host: streaming to %s: %+v audio=%v", name, p, audio != nil)
	go h.sendVideo(ctx, s)
	if audio != nil {
		go h.sendAudio(ctx, s)
	}
	return s, nil
}

func (h *Host) stopSession(s *session) {
	s.cancel()
	s.video.Close()
	if s.audio != nil {
		s.audio.Close()
	}
	<-s.done
	h.mu.Lock()
	if h.active == s {
		h.active = nil
		h.status.Store("idle")
	}
	h.mu.Unlock()
}

func (h *Host) sendVideo(ctx context.Context, s *session) {
	defer close(s.done)
	pk := &stream.Packetizer{FECPercent: h.cfg.FECPercent}
	var id uint32
	for {
		var f *encodedFrame
		var ok bool
		select {
		case <-ctx.Done():
			return
		case f, ok = <-s.video.Frames():
		}
		if !ok {
			if err := s.video.Err(); err != nil {
				s.ctrl.send(&stream.Msg{Type: stream.MsgError, Error: err.Error()})
			}
			return
		}
		fr := &stream.Frame{ID: id, PTS: time.Now().UnixMicro(), Data: f.data}
		if f.key {
			fr.Flags |= stream.FlagKeyframe
		}
		id++
		pkts, err := pk.Packetize(fr)
		if err != nil {
			h.cfg.Logf("host: dropping frame: %v", err)
			continue
		}
		for _, pkt := range pkts {
			if err := s.conn.SendDatagram(pkt); err != nil {
				if ctx.Err() == nil && s.conn.Context().Err() == nil {
					h.cfg.Logf("host: send: %v", err)
				}
				if s.conn.Context().Err() != nil {
					return
				}
				break
			}
		}
	}
}

func (h *Host) sendAudio(ctx context.Context, s *session) {
	var id uint32
	for {
		select {
		case <-ctx.Done():
			return
		case pkt, ok := <-s.audio.Packets():
			if !ok {
				return
			}
			s.conn.SendDatagram(stream.EncodeAudio(&stream.Frame{ID: id, PTS: time.Now().UnixMicro(), Data: pkt}))
			id++
		}
	}
}
