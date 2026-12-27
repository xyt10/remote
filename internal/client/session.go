package client

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/opus"
	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
)

// Options say which host to show and how.
type Options struct {
	Host string
	// Video.Codec can be several with commas, the best first: the first one
	// that the host has is used.
	Video   stream.VideoParams
	Audio   bool
	Display int
	LockEnd bool // the host locks its screen when the session is over
	// ClipData: tell when there is a picture or files on the host's
	// clipboard, see GetClip.
	ClipData bool
}

// EventKind is what happened in a session.
type EventKind string

const (
	EventStatus     EventKind = "status" // connecting
	EventHello      EventKind = "hello"
	EventPairNeeded EventKind = "pair_required"
	EventPairFailed EventKind = "pair_failed"
	EventPaired     EventKind = "paired"
	EventStarted    EventKind = "started"
	EventStats      EventKind = "stats"
	EventClipboard  EventKind = "clipboard"
	EventNotice     EventKind = "notice"
	EventError      EventKind = "error"
)

// Event is news from a session. Only the fields of its kind are set.
type Event struct {
	Kind   EventKind
	Hello  *stream.Msg
	Error  string
	Video  *stream.VideoParams
	Audio  bool
	Text   string
	Notice string
	Stats  Stats
	Clip   *ClipNews // clipboard: not text but this
}

// ClipNews tells of a picture or files on the host's clipboard.
type ClipNews struct {
	ID    int64
	Kind  string // stream.ClipImage or stream.ClipFiles
	Size  int64
	Count int // files and folders that were selected
}

// Stats describe the last second.
type Stats struct {
	FPS, Kbps     float64
	Lost, Skipped int
	Recovered     uint64
	RTT           time.Duration
	Path          mesh.PathInfo
}

// Frame is a complete encoded picture.
type Frame struct {
	Key  bool
	ID   uint32
	PTS  int64
	Data []byte
}

// Handler gets what a session delivers. The functions are called from
// different goroutines and must not block. Audio gets the packets as they
// are, PCM decoded ones (48 kHz stereo).
type Handler struct {
	Event func(Event)
	Frame func(Frame) bool // false: could not take it, a keyframe is needed
	Audio func(*stream.Frame)
	PCM   func(pts int64, samples []float32)
}

// Session is a connection to a host that shows its screen.
type Session struct {
	c      *Client
	h      Handler
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	closed atomic.Bool // by Close
	pins   chan secret
	inputs chan []byte

	mu     sync.Mutex
	opts   Options
	codecs []string // that the host has
	ctrl   *quic.Stream
	qc     *quic.Conn
	stats  sessionStats
	keys   keyframes
	paired bool
}

// Open starts connecting to a host and returns at once; what follows comes as
// events. Done is closed when the session is over.
func (c *Client) Open(ctx context.Context, o Options, h Handler) *Session {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	s := &Session{c: c, h: h, ctx: ctx, cancel: cancel, opts: o, done: make(chan struct{}),
		pins: make(chan secret, 4), inputs: make(chan []byte, 4096)}
	s.keys.waiting = true
	go func() {
		defer close(s.done)
		defer cancel()
		if err := s.run(); err != nil && parent.Err() == nil && !s.closed.Load() {
			s.fail(err.Error())
		}
	}()
	return s
}

// Done is closed when the session is over.
func (s *Session) Done() <-chan struct{} { return s.done }

// Close ends the session and waits until the host has been told.
func (s *Session) Close() {
	s.closed.Store(true)
	s.send(&stream.Msg{Type: stream.MsgStop})
	s.cancel()
	<-s.done
}

// PIN answers the host's question for the PIN it shows.
func (s *Session) PIN(pin string) { s.secret(secret{pin: strings.TrimSpace(pin)}) }

// NewPIN has the host show another PIN.
func (s *Session) NewPIN() { s.secret(secret{}) }

// Password pairs with the password of the host instead
// (stream.FeaturePassword).
func (s *Session) Password(p string) { s.secret(secret{password: p}) }

// secret is a PIN or a password; neither asks for a new PIN.
type secret struct{ pin, password string }

func (s *Session) secret(x secret) {
	select {
	case s.pins <- x:
	default:
	}
}

// RequestKeyframe asks for a picture that needs no earlier ones.
func (s *Session) RequestKeyframe() {
	if s.keys.want() {
		s.send(&stream.Msg{Type: stream.MsgIDR})
	}
}

// Clipboard sends text to the host's clipboard.
func (s *Session) Clipboard(text string) {
	if len(text) <= stream.MaxClipboard {
		s.send(&stream.Msg{Type: stream.MsgClipboard, Text: text})
	}
}

// Action has the host do something (stream.ActionLock, ...).
func (s *Session) Action(a string) { s.send(&stream.Msg{Type: stream.MsgAction, Action: a}) }

// SetLockEnd changes Options.LockEnd.
func (s *Session) SetLockEnd(on bool) { s.restart(func(o *Options) { o.LockEnd = on }) }

// SetDisplay shows another monitor of the host.
func (s *Session) SetDisplay(n int) { s.restart(func(o *Options) { o.Display = n }) }

// SetVideo changes size, frame rate, bit rate or codec.
func (s *Session) SetVideo(v stream.VideoParams) { s.restart(func(o *Options) { o.Video = v }) }

// restart starts the stream again with other options. It begins with a
// keyframe, and what comes before that is useless.
func (s *Session) restart(change func(*Options)) {
	s.mu.Lock()
	change(&s.opts)
	started := s.paired
	s.mu.Unlock()
	if started {
		s.keys.restart()
		s.start()
	}
}

func chooseCodec(wanted string, there []string) string {
	list := strings.Split(wanted, ",")
	for _, c := range list {
		if slices.Contains(there, c) {
			return c
		}
	}
	return list[len(list)-1] // the host says what is wrong with it
}

func (s *Session) start() error {
	s.mu.Lock()
	o := s.opts
	o.Video.Codec = chooseCodec(o.Video.Codec, s.codecs)
	s.mu.Unlock()
	return s.send(&stream.Msg{Type: stream.MsgStart, Video: &o.Video, Audio: o.Audio, Display: o.Display, LockEnd: o.LockEnd})
}

// Input sends an input event. It never waits: while the network is gone the
// events are kept, and mouse movements are the first to go.
func (s *Session) Input(e *stream.InputEvent) { s.input(stream.AppendInput(nil, e)) }

func (s *Session) input(b []byte) {
	if len(s.inputs) > cap(s.inputs)/2 && len(b) > 1 && (b[1] == stream.InputMouseAbs || b[1] == stream.InputMouseRel) {
		return
	}
	select {
	case s.inputs <- b:
	default:
	}
}

func (s *Session) event(e Event) {
	if s.h.Event != nil {
		s.h.Event(e)
	}
}

func (s *Session) fail(msg string) { s.event(Event{Kind: EventError, Error: msg}) }

func (s *Session) send(m *stream.Msg) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctrl == nil {
		return errors.New("not connected")
	}
	return stream.WriteMsg(s.ctrl, m)
}

const connectionLost = "connection to host lost"

func (s *Session) run() error {
	ctx, node := s.ctx, s.c.node
	peer, ok := node.FindPeer(s.opts.Host)
	if !ok {
		return errors.New("unknown host " + s.opts.Host)
	}
	s.event(Event{Kind: EventStatus})
	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	qc, err := node.Dial(dctx, peer.Key, stream.ALPN)
	dcancel()
	if err != nil {
		return errors.New("cannot reach host: " + err.Error())
	}
	defer qc.CloseWithError(0, "bye")
	ctrl, err := qc.OpenStreamSync(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ctrl, s.qc = ctrl, qc
	s.mu.Unlock()
	first := &stream.Msg{Type: stream.MsgHello, Name: node.Self().Name, Version: stream.Version}
	if s.opts.ClipData {
		first.Features = []string{stream.FeatureClipData}
	}
	if err := s.send(first); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { ctrl.CancelRead(0) })
	defer stop()
	hello, err := stream.ReadMsg(ctrl)
	if err != nil || hello.Type != stream.MsgHello {
		return errors.New("bad hello from host")
	}
	s.mu.Lock()
	s.codecs = hello.Codecs
	s.mu.Unlock()
	s.event(Event{Kind: EventHello, Hello: hello})

	// Pairing.
	if !hello.Paired {
		s.send(&stream.Msg{Type: stream.MsgPairStart})
		s.event(Event{Kind: EventPairNeeded})
		for ok := false; !ok; {
			var x secret
			select {
			case <-ctx.Done():
				return nil
			case <-qc.Context().Done():
				return errors.New(connectionLost)
			case x = <-s.pins:
			}
			switch {
			case x.password != "":
				s.send(&stream.Msg{Type: stream.MsgPairPin, Password: true,
					Proof: stream.PasswordProof(stream.PasswordKey(x.password, peer.Key), node.Key(), peer.Key)})
			case x.pin != "":
				s.send(&stream.Msg{Type: stream.MsgPairPin, Proof: stream.PairProof(x.pin, node.Key(), peer.Key)})
			default:
				s.send(&stream.Msg{Type: stream.MsgPairStart})
				continue
			}
			res, err := stream.ReadMsg(ctrl)
			if err != nil {
				return err
			}
			if ok = res.Type == stream.MsgPairResult && res.OK; !ok {
				s.event(Event{Kind: EventPairFailed, Error: res.Error})
			}
		}
		s.event(Event{Kind: EventPaired})
	}

	// Start streaming.
	s.mu.Lock()
	s.paired = true
	s.mu.Unlock()
	s.keys.restart()
	if err := s.start(); err != nil {
		return err
	}
	input, err := qc.OpenUniStreamSync(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer s.cancel()
	wg.Add(3)
	go func() { defer wg.Done(); s.receive(qc) }()
	go func() { defer wg.Done(); s.tick(func() mesh.PathInfo { return node.Path(peer.Key) }) }()
	go func() {
		defer wg.Done()
		// This waits while the network is gone. QUIC ends it when the
		// connection does not come back (mesh.QUICConfig).
		for {
			select {
			case <-ctx.Done():
				return
			case b := <-s.inputs:
				if _, err := input.Write(b); err != nil {
					return // the control reader reports it
				}
			}
		}
	}()

	// Control messages from the host.
	for {
		m, err := stream.ReadMsg(ctrl)
		if err != nil {
			if ctx.Err() == nil {
				s.c.logf("client: connection to %s lost: %v", hello.Name, err)
			}
			return errors.New(connectionLost)
		}
		switch m.Type {
		case stream.MsgStarted:
			s.event(Event{Kind: EventStarted, Video: m.Video, Audio: m.Audio})
		case stream.MsgPong:
			s.stats.setRTT(time.Since(time.Unix(0, m.T)))
		case stream.MsgClipboard:
			e := Event{Kind: EventClipboard, Text: m.Text}
			if m.Kind != "" {
				e.Clip = &ClipNews{ID: m.T, Kind: m.Kind, Size: m.Size, Count: m.Count}
			}
			s.event(e)
		case stream.MsgNotice:
			s.event(Event{Kind: EventNotice, Notice: m.Action, Text: m.Text})
		case stream.MsgError:
			s.fail(m.Error)
			if m.Error == stream.ErrTakenOver {
				return nil
			}
		}
	}
}

// receive handles the datagrams: video and audio.
func (s *Session) receive(qc *quic.Conn) {
	var dec *opus.Decoder
	if s.h.PCM != nil {
		if d, err := opus.NewDecoderWithOutput(48000, 2); err != nil {
			s.c.logf("client: no sound: %v", err)
		} else {
			dec = &d
		}
	}
	pcm := make([]float32, 2*5760) // 120 ms, the longest packet there is
	for {
		// When the connection dies, the control reader reports it.
		pkt, err := qc.ReceiveDatagram(s.ctx)
		if err != nil {
			return
		}
		switch {
		case len(pkt) > 0 && pkt[0] == stream.KindVideo:
			s.stats.reassemble(func(ra *stream.Reassembler) { s.deliver(ra.Add(pkt, time.Now())) })
		case len(pkt) > 0 && pkt[0] == stream.KindAudio:
			f, ok := stream.DecodeAudio(pkt)
			if !ok {
				continue
			}
			if s.h.Audio != nil {
				s.h.Audio(f)
			}
			if dec != nil {
				if n, err := dec.DecodeToFloat32(f.Data, pcm); err == nil && n > 0 {
					s.h.PCM(f.PTS, append([]float32(nil), pcm[:2*n]...))
				}
			}
		}
	}
}

func (s *Session) deliver(res stream.Result) {
	if res.Lost > 0 {
		s.stats.addLost(res.Lost)
		if len(res.Frames) == 0 || res.Frames[0].Flags&stream.FlagKeyframe == 0 {
			s.RequestKeyframe()
		}
	}
	for _, f := range res.Frames {
		key := f.Flags&stream.FlagKeyframe != 0
		if !s.keys.usable(key) {
			s.stats.addSkipped(1)
			continue
		}
		if s.h.Frame != nil && !s.h.Frame(Frame{Key: key, ID: f.ID, PTS: f.PTS, Data: f.Data}) {
			s.RequestKeyframe()
			continue
		}
		s.stats.addFrame(len(f.Data))
	}
}

// tick handles FEC timeouts, pings and stats.
func (s *Session) tick(path func() mesh.PathInfo) {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			s.stats.reassemble(func(ra *stream.Reassembler) { s.deliver(ra.Tick(now)) })
			if s.keys.overdue(now) {
				s.RequestKeyframe()
			}
			if n%50 == 0 {
				s.send(&stream.Msg{Type: stream.MsgPing, T: time.Now().UnixNano()})
				st := s.stats.snapshot()
				st.Path = path()
				s.event(Event{Kind: EventStats, Stats: st})
			}
		}
	}
}

// keyframes knows whether the next picture has to be a keyframe.
type keyframes struct {
	mu      sync.Mutex
	waiting bool
	asked   time.Time
}

// restart: the stream begins with a keyframe; only ask if it is overdue.
func (k *keyframes) restart() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.waiting, k.asked = true, time.Now().Add(2*time.Second)
}

// want notes that one is needed and tells whether to ask now.
func (k *keyframes) want() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.waiting = true
	now := time.Now()
	if now.Sub(k.asked) <= 300*time.Millisecond {
		return false
	}
	k.asked = now
	return true
}

// overdue: keep asking while we wait, as the request or the keyframe itself
// may have been lost.
func (k *keyframes) overdue(now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.waiting && now.Sub(k.asked) > time.Second
}

func (k *keyframes) usable(key bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if key {
		k.waiting = false
	}
	return !k.waiting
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

	raMu sync.Mutex
	ra   stream.Reassembler
}

// reassemble: packets and timeouts come from two goroutines, and the frames
// have to leave in order.
func (s *sessionStats) reassemble(f func(*stream.Reassembler)) {
	s.raMu.Lock()
	defer s.raMu.Unlock()
	f(&s.ra)
}

func (s *sessionStats) addFrame(n int) {
	s.mu.Lock()
	s.frames++
	s.bytes += n
	s.mu.Unlock()
}
func (s *sessionStats) addLost(n int)          { s.mu.Lock(); s.lost += n; s.mu.Unlock() }
func (s *sessionStats) addSkipped(n int)       { s.mu.Lock(); s.skipped += n; s.mu.Unlock() }
func (s *sessionStats) setRTT(d time.Duration) { s.mu.Lock(); s.rtt = d; s.mu.Unlock() }

func (s *sessionStats) snapshot() Stats {
	var rs stream.ReassemblerStats
	s.reassemble(func(ra *stream.Reassembler) { rs = ra.Stats() })
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	dt := now.Sub(s.lastSnap).Seconds()
	if s.lastSnap.IsZero() || dt <= 0 {
		dt = 1
	}
	st := Stats{FPS: float64(s.frames) / dt, Kbps: float64(s.bytes) * 8 / 1000 / dt, Lost: s.lost, Skipped: s.skipped,
		Recovered: rs.Recovered - s.lastRS.Recovered, RTT: s.rtt}
	s.frames, s.bytes, s.lost, s.skipped = 0, 0, 0, 0
	s.lastSnap, s.lastRS = now, rs
	return st
}
