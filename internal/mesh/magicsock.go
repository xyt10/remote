package mesh

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/xyt10/remote/internal/disco"
	"github.com/xyt10/remote/internal/key"
)

// PeerAddr is the address QUIC sees for a peer. It names the peer by key, not
// by ip:port, so the underlying path (direct UDP, relay, a new NAT mapping)
// can change without QUIC noticing. Same idea as Tailscale's magicsock.
type PeerAddr struct{ Key key.Public }

func (a PeerAddr) Network() string { return "remote" }
func (a PeerAddr) String() string  { return "peer-" + a.Key.String() }

const (
	pathTimeout       = 8 * time.Second  // direct path is dropped without a pong for this long
	heartbeatInterval = 2 * time.Second  // ping the current direct path this often
	rediscoverEvery   = 15 * time.Second // re-ping every endpoint to look for a better path
	discoveryMinGap   = 3 * time.Second
	activeWindow      = 30 * time.Second // peers we sent/received within this are "active"
)

type packet struct {
	b    []byte
	from key.Public
}

type pendingPing struct {
	peer key.Public
	ep   netip.AddrPort
	sent time.Time
}

type peerState struct {
	key         key.Public
	endpoints   []netip.AddrPort
	best        netip.AddrPort
	bestLatency time.Duration
	lastPong    time.Time
	lastDisco   time.Time
	lastFull    time.Time
	lastActive  time.Time
}

func (p *peerState) directValid(now time.Time) bool {
	return p.best.IsValid() && now.Sub(p.lastPong) < pathTimeout
}

// Conn is a net.PacketConn that carries packets to peers over the best
// available path: a direct UDP path found by disco hole punching, or the
// relay as a fallback.
type Conn struct {
	priv key.Private
	pub  key.Public
	udp  *net.UDPConn
	logf func(string, ...any)

	recv      chan packet
	closed    chan struct{}
	readStop  chan struct{}
	stopOnce  sync.Once
	closeOnce sync.Once

	mu       sync.Mutex
	peers    map[key.Public]*peerState
	byEP     map[netip.AddrPort]key.Public
	pings    map[disco.TxID]pendingPing
	relay    *relayClient
	stunAddr netip.AddrPort
	stunTx   disco.TxID
	observed netip.AddrPort
	localEPs []netip.AddrPort

	onObserved func(netip.AddrPort)
	forceRelay bool
	debugLoss  float64
	debugDrop  func() bool
}

// newConn makes a Conn; it does nothing before start.
func newConn(priv key.Private, udp *net.UDPConn, logf func(string, ...any)) *Conn {
	return &Conn{
		priv:     priv,
		pub:      priv.Public(),
		udp:      udp,
		logf:     logf,
		recv:     make(chan packet, 1024),
		closed:   make(chan struct{}),
		readStop: make(chan struct{}),
		peers:    map[key.Public]*peerState{},
		byEP:     map[netip.AddrPort]key.Public{},
		pings:    map[disco.TxID]pendingPing{},
	}
}

// start begins to receive. Packets can arrive at once, when others still know
// this port from before a restart, so everything has to be set by now.
func (c *Conn) start() {
	go c.readUDP()
	go c.heartbeat()
}

// ---- net.PacketConn ----

func (c *Conn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case p := <-c.recv:
		return copy(b, p.b), PeerAddr{p.from}, nil
	case <-c.readStop:
		return 0, nil, os.ErrDeadlineExceeded
	case <-c.closed:
		return 0, nil, net.ErrClosed
	}
}

func (c *Conn) WriteTo(b []byte, addr net.Addr) (int, error) {
	pa, ok := addr.(PeerAddr)
	if !ok {
		return 0, errors.New("magicsock: not a peer address")
	}
	now := time.Now()
	c.mu.Lock()
	p := c.peers[pa.Key]
	if p == nil {
		c.mu.Unlock()
		return len(b), nil // unknown peer: drop silently like UDP
	}
	p.lastActive = now
	if p.directValid(now) {
		ep := p.best
		c.mu.Unlock()
		c.udp.WriteToUDPAddrPort(b, ep)
		return len(b), nil
	}
	needDisco := now.Sub(p.lastDisco) > discoveryMinGap
	if needDisco {
		p.lastDisco = now
	}
	relay := c.relay
	c.mu.Unlock()
	if relay != nil {
		relay.Send(pa.Key, b)
	}
	if needDisco {
		c.startDiscovery(pa.Key, true)
	}
	return len(b), nil
}

func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.udp.Close()
	})
	return nil
}

// SetReadDeadline only knows a time in the past, which is how QUIC stops
// reading for good when it closes.
func (c *Conn) SetReadDeadline(t time.Time) error {
	if !t.IsZero() && !t.After(time.Now()) {
		c.stopOnce.Do(func() { close(c.readStop) })
	}
	return nil
}

func (c *Conn) LocalAddr() net.Addr                { return PeerAddr{c.pub} }
func (c *Conn) SetDeadline(t time.Time) error      { return nil }
func (c *Conn) SetWriteDeadline(t time.Time) error { return nil }

// ---- peers ----

// setPeers replaces the set of known peers from a network map.
func (c *Conn) setPeers(peers map[key.Public][]netip.AddrPort) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, eps := range peers {
		p := c.peers[k]
		if p == nil {
			p = &peerState{key: k}
			c.peers[k] = p
		}
		p.endpoints = mergeEPs(eps, p.endpoints)
	}
	for k := range c.peers {
		if _, ok := peers[k]; !ok {
			delete(c.peers, k)
		}
	}
	for ep, k := range c.byEP {
		if _, ok := c.peers[k]; !ok {
			delete(c.byEP, ep)
		}
	}
}

func mergeEPs(a, b []netip.AddrPort) []netip.AddrPort {
	out := append([]netip.AddrPort(nil), a...)
	for _, e := range b {
		dup := false
		for _, o := range out {
			if o == e {
				dup = true
				break
			}
		}
		if !dup && len(out) < 16 {
			out = append(out, e)
		}
	}
	return out
}

// PathInfo describes how packets currently reach a peer.
type PathInfo struct {
	Direct   bool          `json:"direct"`
	Endpoint string        `json:"endpoint,omitempty"`
	Latency  time.Duration `json:"latency"`
}

func (c *Conn) pathInfo(k key.Public) PathInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.peers[k]
	if p == nil || !p.directValid(time.Now()) {
		return PathInfo{}
	}
	return PathInfo{Direct: true, Endpoint: p.best.String(), Latency: p.bestLatency}
}

// ---- disco ----

func (c *Conn) myEndpoints() []netip.AddrPort {
	c.mu.Lock()
	defer c.mu.Unlock()
	eps := append([]netip.AddrPort(nil), c.localEPs...)
	if c.observed.IsValid() {
		eps = mergeEPs([]netip.AddrPort{c.observed}, eps)
	}
	return eps
}

// startDiscovery pings every candidate endpoint of a peer and, if asked,
// tells the peer through the relay to ping us back at the same time so both
// NATs open a hole ("call me maybe").
func (c *Conn) startDiscovery(k key.Public, callMeMaybe bool) {
	c.mu.Lock()
	p := c.peers[k]
	if p == nil {
		c.mu.Unlock()
		return
	}
	p.lastFull = time.Now()
	eps := append([]netip.AddrPort(nil), p.endpoints...)
	relay := c.relay
	c.mu.Unlock()
	for _, ep := range eps {
		c.sendPing(k, ep)
	}
	if callMeMaybe && relay != nil {
		m := &disco.Message{Type: disco.TypeCallMeMaybe, TxID: disco.NewTxID(), Endpoints: c.myEndpoints()}
		relay.Send(k, disco.Encode(m, c.priv))
	}
}

func (c *Conn) sendPing(k key.Public, ep netip.AddrPort) {
	if c.forceRelay {
		return
	}
	tx := disco.NewTxID()
	c.mu.Lock()
	c.pings[tx] = pendingPing{peer: k, ep: ep, sent: time.Now()}
	c.mu.Unlock()
	c.udp.WriteToUDPAddrPort(disco.Encode(&disco.Message{Type: disco.TypePing, TxID: tx}, c.priv), ep)
}

func (c *Conn) handleDiscoUDP(pkt []byte, src netip.AddrPort) {
	m, err := disco.Decode(pkt)
	if err != nil {
		return
	}
	switch m.Type {
	case disco.TypeStunResponse:
		c.mu.Lock()
		ok := m.TxID == c.stunTx && src == c.stunAddr
		changed := ok && m.Addr != c.observed
		if ok {
			c.observed = m.Addr
		}
		cb := c.onObserved
		c.mu.Unlock()
		if changed && cb != nil {
			cb(m.Addr)
		}
	case disco.TypePing:
		c.mu.Lock()
		p := c.peers[m.Sender]
		if p == nil {
			c.mu.Unlock()
			return
		}
		c.byEP[src] = m.Sender
		p.endpoints = mergeEPs(p.endpoints, []netip.AddrPort{src})
		needPing := !p.directValid(time.Now())
		c.mu.Unlock()
		c.udp.WriteToUDPAddrPort(disco.Encode(&disco.Message{Type: disco.TypePong, TxID: m.TxID, Addr: src}, c.priv), src)
		if needPing {
			// We may have learned a path the peer can reach us on; confirm
			// it in our direction too.
			c.sendPing(m.Sender, src)
		}
	case disco.TypePong:
		now := time.Now()
		c.mu.Lock()
		pp, ok := c.pings[m.TxID]
		delete(c.pings, m.TxID)
		p := c.peers[m.Sender]
		if !ok || p == nil || pp.peer != m.Sender || pp.ep != src {
			c.mu.Unlock()
			return
		}
		lat := now.Sub(pp.sent)
		c.byEP[src] = m.Sender
		wasDirect := p.directValid(now)
		if !wasDirect || p.best == src || lat < p.bestLatency*8/10 {
			if p.best != src {
				c.logf("magicsock: direct path to %s via %s (%v)", m.Sender.Short(), src, lat.Round(time.Millisecond))
			}
			p.best, p.bestLatency, p.lastPong = src, lat, now
		}
		c.mu.Unlock()
	}
}

func (c *Conn) handleDiscoRelay(from key.Public, pkt []byte) {
	m, err := disco.Decode(pkt)
	if err != nil || m.Sender != from || m.Type != disco.TypeCallMeMaybe {
		return
	}
	c.mu.Lock()
	p := c.peers[from]
	if p != nil {
		p.endpoints = mergeEPs(m.Endpoints, p.endpoints)
		p.lastActive = time.Now()
	}
	c.mu.Unlock()
	if p != nil {
		c.startDiscovery(from, false)
	}
}

// ---- receive paths ----

func (c *Conn) deliver(from key.Public, b []byte) {
	if c.debugLoss > 0 && rand.Float64() < c.debugLoss || c.debugDrop != nil && c.debugDrop() {
		return
	}
	select {
	case c.recv <- packet{b: b, from: from}:
	case <-c.closed:
	default: // receiver is behind: drop like a full socket buffer
	}
}

func (c *Conn) readUDP() {
	buf := make([]byte, 65536)
	for {
		n, src, err := c.udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			select {
			case <-c.closed:
				return
			default:
			}
			// e.g. Windows reports ICMP port unreachable as a read error.
			time.Sleep(time.Millisecond)
			continue
		}
		src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
		pkt := buf[:n]
		if disco.IsDisco(pkt) {
			c.handleDiscoUDP(pkt, src)
			continue
		}
		c.mu.Lock()
		k, ok := c.byEP[src]
		c.mu.Unlock()
		if !ok {
			continue // not from a verified endpoint
		}
		c.deliver(k, append([]byte(nil), pkt...))
	}
}

func (c *Conn) onRelayPacket(from key.Public, b []byte) {
	if disco.IsDisco(b) {
		c.handleDiscoRelay(from, b)
		return
	}
	c.mu.Lock()
	known := c.peers[from] != nil
	c.mu.Unlock()
	if known {
		c.deliver(from, b)
	}
}

func (c *Conn) heartbeat() {
	t := time.NewTicker(heartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-c.closed:
			return
		case <-t.C:
		}
		now := time.Now()
		type job struct {
			k    key.Public
			ep   netip.AddrPort
			full bool
		}
		var jobs []job
		c.mu.Lock()
		for tx, pp := range c.pings {
			if now.Sub(pp.sent) > 10*time.Second {
				delete(c.pings, tx)
			}
		}
		for k, p := range c.peers {
			if now.Sub(p.lastActive) > activeWindow {
				continue
			}
			if p.best.IsValid() && !p.directValid(now) {
				c.logf("magicsock: direct path to %s via %s lost, using relay", k.Short(), p.best)
				p.best = netip.AddrPort{}
			}
			if p.best.IsValid() {
				jobs = append(jobs, job{k: k, ep: p.best})
			}
			if now.Sub(p.lastFull) > rediscoverEvery {
				jobs = append(jobs, job{k: k, full: true})
			}
		}
		c.mu.Unlock()
		for _, j := range jobs {
			if j.full {
				c.startDiscovery(j.k, true)
			} else {
				c.sendPing(j.k, j.ep)
			}
		}
	}
}

// sendSTUN asks the coordinator for our public address.
func (c *Conn) sendSTUN() {
	c.mu.Lock()
	addr := c.stunAddr
	c.stunTx = disco.NewTxID()
	tx := c.stunTx
	c.mu.Unlock()
	if addr.IsValid() {
		c.udp.WriteToUDPAddrPort(disco.Encode(&disco.Message{Type: disco.TypeStunRequest, TxID: tx}, c.priv), addr)
	}
}
