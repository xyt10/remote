// Package host is the streaming server, the role Sunshine plays: it accepts
// connections from paired clients over the mesh, captures and encodes the
// screen (and audio), sends it as FEC protected datagrams and injects the
// client's keyboard, mouse and gamepad input.
package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/bundle"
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
	// NoClipboard turns clipboard sync off; NoFiles turns file transfer off.
	NoClipboard bool
	NoFiles     bool
	// FilesDir receives uploaded files (default: ~/Downloads).
	FilesDir  string
	Clipboard Clipboard // overrides the platform clipboard (tests)
	// PointerRegion: see InjectorOptions.
	PointerRegion string
	Injector      Injector // overrides the platform injector (tests)
	// Awake: AwakeStream (default), AwakeAlways or AwakeOff.
	Awake string
	// ShowPIN shows pairing PINs on this computer's screen, too.
	ShowPIN bool
	SignIn  bool // see InjectorOptions
	// System overrides locking, sleep, restart, shutdown and privacy (tests).
	System func(action string) error
	Logf   func(string, ...any)

	// Version is that of the program.
	Version string
	// Update replaces the program by the newest release and returns its
	// version. program is a copy of the release if somebody has one here,
	// else nil. Without this function the host cannot update itself.
	Update func(ctx context.Context, program io.Reader, say func(done, total int64)) (string, error)
	// Updated is called when it is time to start the new program.
	Updated func()
}

// Host serves streams.
type Host struct {
	cfg     Config
	node    *mesh.Node
	pairing *Pairing
	input   Injector
	hasFF   bool
	clip    Clipboard

	clipMu   sync.Mutex
	clipLast string // clip.Content.ID of what was last seen on or written to the host clipboard
	offer    *clipOffer

	mu         sync.Mutex
	active     *session
	watcher    key.Public // whose session was started last, until it leaves
	conns      map[*quic.Conn]key.Public
	inputOwner *quic.Conn   // connection whose input was injected last
	status     atomic.Value // string
	frameID    atomic.Uint32
	pinShown   atomic.Bool // a PIN window is open

	updating sync.Mutex

	privMu  sync.Mutex
	private func() // ends privacy, nil if it is off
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
		cfg.MaxFPS = 144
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
	h := &Host{cfg: cfg, node: node, pairing: p, conns: map[*quic.Conn]key.Public{}}
	if cfg.FFmpeg.Path == "" || cfg.FFmpeg.Path == "auto" {
		cfg.FFmpeg.Path = resolveFFmpeg(cfg.Logf)
	}
	if path, err := exec.LookPath(cfg.FFmpeg.Path); err == nil {
		h.hasFF = true
		h.cfg.FFmpeg.Path = path
		h.cfg.FFmpeg.chooseEncoders()
		cfg.Logf("host: ffmpeg found, H.264 encoder: %s", h.cfg.FFmpeg.Encoder)
		for codec, e := range h.cfg.FFmpeg.more {
			cfg.Logf("host: %s encoder: %s", codec, e)
		}
	} else {
		cfg.Logf("host: ffmpeg not found, only the JPEG fallback codec is available")
	}
	if cfg.Injector != nil {
		h.input = cfg.Injector
	} else if cfg.NoInput {
		h.input = nopInjector{}
	} else {
		h.input = newInjector(InjectorOptions{Logf: cfg.Logf, PointerRegion: cfg.PointerRegion, SignIn: cfg.SignIn})
	}
	switch {
	case cfg.NoClipboard:
	case cfg.Clipboard != nil:
		h.clip = cfg.Clipboard
	default:
		h.clip = newClipboard()
		if h.clip == nil {
			cfg.Logf("host: clipboard sync unavailable (Linux: install wl-clipboard, xclip or xsel)")
		}
	}
	p.notify = func(pp *PendingPIN) {
		cfg.Logf("host: ==== pairing request from %q: PIN %s (valid 2 minutes) ====", pp.Name, pp.PIN)
		if cfg.ShowPIN && h.pinShown.CompareAndSwap(false, true) {
			go func() {
				defer h.pinShown.Store(false)
				h.showPINs()
			}()
		}
	}
	h.status.Store("idle")
	return h, nil
}

// resolveFFmpeg picks the ffmpeg this build carries, or the one on PATH.
func resolveFFmpeg(logf func(string, ...any)) string {
	p, err := bundle.Path(bundle.FFmpeg)
	if err == nil {
		f, _ := bundle.Info(bundle.FFmpeg)
		logf("host: using the bundled ffmpeg (%s)", f.Version)
		return p
	}
	if !errors.Is(err, bundle.ErrNotBundled) {
		logf("host: bundled ffmpeg unavailable: %v", err)
	}
	return "ffmpeg"
}

// PendingPINs lists PINs waiting to be entered on a client.
func (h *Host) PendingPINs() []PendingPIN { return h.pairing.Pending() }

// Pairing returns the pairing store.
func (h *Host) Pairing() *Pairing { return h.pairing }

// SetPassword sets the password that pairs a client without anybody here to
// read a PIN, or removes it ("").
func (h *Host) SetPassword(p string) error { return h.pairing.SetPassword(p, h.node.Key()) }

// Unpair revokes a client and drops its connections, which ends a stream it
// is watching right now.
func (h *Host) Unpair(k key.Public) error {
	err := h.pairing.Unpair(k)
	h.mu.Lock()
	var drop []*quic.Conn
	for c, pk := range h.conns {
		if pk == k {
			drop = append(drop, c)
		}
	}
	h.mu.Unlock()
	for _, c := range drop {
		c.CloseWithError(1, "unpaired")
	}
	if len(drop) > 0 {
		h.cfg.Logf("host: unpaired %s, closed %d connection(s)", k.Short(), len(drop))
	}
	return err
}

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
	defer h.setPrivacy(false)
	go func() { <-ctx.Done(); ln.Close() }()
	switch h.cfg.Awake {
	case AwakeAlways:
		defer keepReachable()()
	case AwakeStream:
		go h.stayUpWhenWoken(ctx)
	}
	// Say goodbye before the network goes, so the clients know at once.
	var conns sync.WaitGroup
	defer func() {
		done := make(chan struct{})
		go func() { conns.Wait(); close(done) }()
		select {
		case <-done:
			time.Sleep(50 * time.Millisecond) // QUIC sends on its own time
		case <-time.After(3 * time.Second):
		}
	}()
	h.cfg.Logf("host: ready, waiting for clients")
	for {
		c, err := ln.Accept(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		conns.Add(1)
		go func() { defer conns.Done(); h.serveConn(ctx, c) }()
	}
}

// stayUpWhenWoken gives whoever woke this computer from afar the time to
// connect. Windows would go back to sleep after two minutes, macOS after
// less than one.
func (h *Host) stayUpWhenWoken(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.node.Woken():
		}
		h.cfg.Logf("host: woken from afar, staying up for %v", wokenStay)
		release := keepReachable()
		select {
		case <-ctx.Done():
		case <-time.After(wokenStay):
		}
		release()
	}
}

const wokenStay = 5 * time.Minute

func (h *Host) features() []string {
	var f []string
	if h.clip != nil {
		f = append(f, stream.FeatureClipboard)
		if Rich(h.clip) != nil {
			f = append(f, stream.FeatureClipData)
		}
	}
	if !h.cfg.NoFiles {
		f = append(f, stream.FeatureFiles)
	}
	if canLock {
		f = append(f, stream.FeatureLock)
	}
	if !h.cfg.NoInput && canTypeText() {
		f = append(f, stream.FeatureText)
	}
	if isService() {
		f = append(f, stream.FeatureSecure)
	}
	if !h.cfg.NoInput && canSecureAttention() {
		f = append(f, stream.FeatureSAS)
	}
	if canPower && !h.cfg.NoInput {
		f = append(f, stream.FeaturePower)
	}
	if canPrivacy() && !h.cfg.NoInput {
		f = append(f, stream.FeaturePrivacy)
	}
	if h.pairing.HasPassword() {
		f = append(f, stream.FeaturePassword)
	}
	return f
}

func (h *Host) codecs() []string {
	if h.hasFF {
		c := []string{"h264", "jpeg"}
		for _, more := range []string{"hevc", "av1"} {
			if h.cfg.FFmpeg.more[more] != "" {
				c = append(c, more)
			}
		}
		return c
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
	h.mu.Lock()
	h.conns[c] = peer
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.conns, c)
		h.mu.Unlock()
	}()
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	s, err := c.AcceptStream(actx)
	cancel()
	if err != nil {
		return
	}
	ctrl := &ctrlWriter{s: s}
	hello, err := stream.ReadMsg(s)
	if err != nil {
		return
	}
	switch hello.Type {
	case stream.MsgHello:
	case stream.MsgUpdate:
		h.serveUpdate(ctx, s, name, h.pairing.IsPaired(peer), hello.Action)
		s.Close()
		select {
		case <-c.Context().Done():
		case <-time.After(10 * time.Second):
		}
		return
	case stream.MsgClipGet, stream.MsgClipPut:
		h.serveClip(s, name, peer, hello)
		select {
		case <-c.Context().Done():
		case <-time.After(2 * time.Minute):
		}
		return
	case stream.MsgFileList, stream.MsgFileGet, stream.MsgFilePut:
		if !h.pairing.IsPaired(peer) {
			s.CancelRead(0)
			fileErr(s, errors.New("not paired: connect to this host once to pair"))
			s.Close()
			select {
			case <-c.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		h.serveFile(s, name, hello)
		// Closing the connection now would drop data still in flight: the
		// client hangs up once it has everything.
		select {
		case <-c.Context().Done():
		case <-time.After(2 * time.Minute):
		}
		return
	default:
		return
	}
	h.cfg.Logf("host: %s (%s) connected, path %+v", name, peer.Short(), h.node.Path(peer))
	reply := &stream.Msg{Type: stream.MsgHello, Name: h.node.Self().Name, Version: stream.Version, Paired: h.pairing.IsPaired(peer), Codecs: h.codecs(), Features: h.features(), Build: h.cfg.Version}
	if w, hh := screenSize(); w > 0 {
		reply.Screen = &stream.Size{W: w, H: hh}
	}
	if c := h.cfg.FFmpeg.Capture; c == "" || c == "auto" {
		reply.Displays = publicDisplays(listDisplays())
	}
	if err := ctrl.send(reply); err != nil {
		return
	}

	go h.serveInput(ctx, c, peer)

	var sess *session
	var pairErr error             // why the last PIN request was refused
	watching := false             // since the first stream until the client stops
	lockEnd, left := false, false // left: on purpose
	defer func() {
		if sess != nil {
			h.stopSession(sess)
		}
		if watching {
			h.watcherGone(peer, lockEnd, left)
		}
	}()
	for {
		m, err := stream.ReadMsg(s)
		if err != nil {
			h.cfg.Logf("host: %s disconnected (%v)", name, err)
			// Hanging up can overtake the message that says so.
			var bye *quic.ApplicationError
			left = errors.As(err, &bye) && bye.Remote && bye.ErrorCode == 0
			return
		}
		switch m.Type {
		case stream.MsgPairStart:
			if _, pairErr = h.pairing.Start(peer, name); pairErr != nil {
				h.cfg.Logf("host: pairing request from %s refused: %v", name, pairErr)
			}
		case stream.MsgPairPin:
			// The client reads one reply per PIN, so a refused PIN request
			// is reported here.
			err, refused := pairErr, pairErr
			if m.Password {
				refused = nil
				err = h.pairing.FinishPassword(peer, name, h.node.Key(), m.Proof)
			} else if err == nil {
				err = h.pairing.Finish(peer, h.node.Key(), m.Proof)
			}
			res := &stream.Msg{Type: stream.MsgPairResult, OK: err == nil}
			if err != nil {
				res.Error = err.Error()
				if refused == nil {
					h.cfg.Logf("host: %s from %s", err, name)
				}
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
			lockEnd, left = m.LockEnd, false
			h.mu.Lock()
			h.watcher = peer
			h.mu.Unlock()
			sess, err = h.startSession(c, ctrl, name, m, slices.Contains(hello.Features, stream.FeatureClipData))
			if err != nil {
				ctrl.send(&stream.Msg{Type: stream.MsgError, Error: err.Error()})
				continue
			}
			watching = true
		case stream.MsgStop:
			if sess != nil {
				h.stopSession(sess)
				sess = nil
			}
			if watching {
				watching = false
				h.watcherGone(peer, lockEnd, true)
			}
		case stream.MsgIDR:
			if sess != nil {
				sess.video.RequestKeyframe()
			}
		case stream.MsgPing:
			ctrl.send(&stream.Msg{Type: stream.MsgPong, T: m.T})
		case stream.MsgClipboard:
			// Only the client that is watching may change the clipboard.
			if sess != nil && h.pairing.IsPaired(peer) {
				h.setClipboard(m.Text)
			}
		case stream.MsgAction:
			if sess != nil && h.pairing.IsPaired(peer) {
				if err := h.action(name, m.Action); err != nil {
					h.cfg.Logf("host: %s: %v", m.Action, err)
					ctrl.send(&stream.Msg{Type: stream.MsgNotice, Action: stream.NoticeFailed, Text: err.Error()})
				}
			}
		}
	}
}

func (h *Host) serveInput(ctx context.Context, c *quic.Conn, peer key.Public) {
	// Lift held keys and unplug pads only if this connection was the one
	// controlling the machine; another client may be playing right now.
	defer func() {
		h.mu.Lock()
		owner := h.inputOwner == c
		if owner {
			h.inputOwner = nil
		}
		h.mu.Unlock()
		if owner {
			h.input.ReleaseAll()
		}
	}()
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
				h.mu.Lock()
				h.inputOwner = c
				h.mu.Unlock()
				h.input.Inject(e)
			}
		}
	}
}

// ---- streaming session ----

type session struct {
	clipData bool // the client takes pictures and files, too

	sleep  func() // lets the computer sleep again
	name   string
	conn   *quic.Conn
	ctrl   *ctrlWriter
	video  VideoSource
	audio  AudioSource
	cancel context.CancelFunc
	done   chan struct{}
}

func (h *Host) startSession(c *quic.Conn, ctrl *ctrlWriter, name string, m *stream.Msg, clipData bool) (*session, error) {
	if m.Video == nil {
		return nil, errors.New("missing video parameters")
	}
	p := *m.Video
	p.FPS = min(max(p.FPS, 1), h.cfg.MaxFPS)
	p.BitrateKbps = min(max(p.BitrateKbps, 500), h.cfg.MaxKbps)
	// Which monitor: only the built-in capture can choose.
	fc := h.cfg.FFmpeg
	auto := fc.Capture == "" || fc.Capture == "auto"
	if auto {
		fc.disp = pickDisplay(listDisplays(), m.Display)
	}
	if ds, ok := h.input.(displaySetter); ok {
		ds.setDisplay(fc.disp)
	}
	fc.notice = func(code string) { ctrl.send(&stream.Msg{Type: stream.MsgNotice, Action: code}) }
	if _, off := h.input.(nopInjector); auto && !off && !InputAllowed() {
		fc.notice(NoticeInputPermission)
	}
	var video VideoSource
	var err error
	if (p.Codec == "hevc" || p.Codec == "av1") && fc.more[p.Codec] == "" {
		p.Codec = "h264"
	}
	switch p.Codec {
	case "h264", "hevc", "av1":
		if !h.hasFF {
			return nil, errors.New("h264 needs ffmpeg on the host; use the jpeg codec")
		}
		video, err = startFFmpegVideo(fc, p)
	case "jpeg":
		switch test := fc.Capture == "test"; {
		case test || nativeScreenshot:
			video = startJPEGVideo(p, test, fc.disp, fc.notice, h.cfg.Logf)
		case h.hasFF:
			video, err = startFFmpegJPEG(fc, p)
		default:
			return nil, errors.New("screen capture on this host needs ffmpeg (macOS: brew install ffmpeg)")
		}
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
	s := &session{clipData: clipData, name: name, conn: c, ctrl: ctrl, video: video, audio: audio, cancel: cancel, done: make(chan struct{})}

	s.sleep = func() {}
	if h.cfg.Awake != AwakeOff {
		s.sleep = keepScreenOn()
	}

	h.mu.Lock()
	old := h.active
	h.active = s
	h.mu.Unlock()
	if old != nil {
		// One stream at a time: a new viewer takes over the screen.
		old.ctrl.send(&stream.Msg{Type: stream.MsgError, Error: stream.ErrTakenOver})
		h.stopSession(old)
	}

	ctrl.send(&stream.Msg{Type: stream.MsgStarted, Video: &p, Audio: audio != nil})
	h.status.Store(fmt.Sprintf("streaming to %s (%s %dfps %dkbps)", name, p.Codec, p.FPS, p.BitrateKbps))
	h.cfg.Logf("host: streaming to %s: %+v audio=%v", name, p, audio != nil)
	go h.sendVideo(ctx, s)
	go h.watchClipboard(ctx, s)
	if audio != nil {
		go h.sendAudio(ctx, s)
	}
	return s, nil
}

func (h *Host) stopSession(s *session) {
	s.cancel()
	s.sleep()
	s.video.Close()
	if s.audio != nil {
		s.audio.Close()
	}
	// sendVideo can be stuck in SendDatagram on a stalled connection until
	// QUIC gives up on it; do not hold up the next session for that.
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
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
	var gate frameGate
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
		skipping := gate.skipping
		if send, wantKey := gate.pass(f, time.Now()); !send {
			if !skipping {
				// The network is too slow. The client notices by the gap,
				// counts it as a loss and asks for fewer bits.
				h.frameID.Add(1)
			}
			if wantKey {
				s.video.RequestKeyframe()
			}
			continue
		}
		// IDs continue across sessions: the client's reassembler drops ids
		// below the ones it has seen, so a restarted stream (another
		// display) must not start again at 0.
		fr := &stream.Frame{ID: h.frameID.Add(1), PTS: time.Now().UnixMicro(), Data: f.data}
		if f.key {
			fr.Flags |= stream.FlagKeyframe
		}
		pkts, err := pk.Packetize(fr)
		if err != nil {
			h.cfg.Logf("host: dropping frame: %v", err)
			continue
		}
		for _, pkt := range pkts {
			if ctx.Err() != nil {
				return
			}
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

// watcherGone ends what was meant for the time that somebody is watching. A
// client that went by accident gets a while to come back.
func (h *Host) watcherGone(peer key.Public, lock, left bool) {
	if left {
		h.mu.Lock()
		if h.watcher == peer {
			h.watcher = key.Public{}
		}
		h.mu.Unlock()
	}
	free := func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.active == nil }
	end := func() {
		if !free() {
			return
		}
		if lock {
			if err := h.action("the end", stream.ActionLock); err != nil {
				h.cfg.Logf("host: lock screen: %v", err)
			}
		}
		h.action("the end", stream.ActionPrivacyOff)
	}
	if left {
		end()
		return
	}
	time.AfterFunc(lostStay, end)
}

const lostStay = 30 * time.Second

// setPrivacy hides what is going on from whoever sits at this computer.
func (h *Host) setPrivacy(on bool) error {
	h.privMu.Lock()
	defer h.privMu.Unlock()
	if on == (h.private != nil) {
		return nil
	}
	if !on {
		h.private()
		h.private = nil
		return nil
	}
	end, err := startPrivacy(h.cfg.Logf)
	if err == nil {
		h.private = end
	}
	return err
}

func (h *Host) action(from, a string) error {
	if h.cfg.System != nil {
		return h.cfg.System(a)
	}
	switch a {
	case stream.ActionLock:
		h.cfg.Logf("host: %s locked the screen", from)
		return lockScreen()
	case stream.ActionSAS:
		if h.cfg.NoInput {
			return nil
		}
		h.cfg.Logf("host: %s pressed Ctrl+Alt+Del", from)
		return secureAttention()
	case stream.ActionSleep, stream.ActionRestart, stream.ActionShutdown:
		if h.cfg.NoInput || !canPower {
			return errors.New("not allowed")
		}
		h.cfg.Logf("host: %s asked for %s", from, a)
		return power(a)
	case stream.ActionPrivacyOn, stream.ActionPrivacyOff:
		if h.cfg.NoInput {
			return errors.New("not allowed")
		}
		h.cfg.Logf("host: %s: %s", from, a)
		return h.setPrivacy(a == stream.ActionPrivacyOn)
	}
	return nil
}
