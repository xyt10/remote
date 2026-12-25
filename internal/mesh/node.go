// Package mesh joins a node to the network: it registers with the
// coordinator, follows the network map, finds direct paths to peers (or
// falls back to the relay) and offers QUIC connections to peers by key.
// It plays the part of tailscaled / tsnet.
package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/wol"
)

// Config configures a Node.
type Config struct {
	ControlURL string // e.g. http://coord.example.com:7470
	AuthKey    string
	Name       string
	StateDir   string      // holds node.key
	Port       int         // local UDP port, 0 = random
	Host       bool        // advertise as a streaming host
	ForceRelay bool        // never use direct paths (debugging)
	DebugLoss  float64     // drop this fraction of incoming packets (testing)
	DebugDrop  func() bool // drop an incoming packet when true (testing)
	Logf       func(string, ...any)
}

// Node is a running mesh member.
type Node struct {
	cfg  Config
	priv key.Private
	pub  key.Public
	conn *Conn
	tr   *quic.Transport
	hc   *http.Client

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when all is closed

	regMu   sync.Mutex
	regKick chan struct{}

	mu      sync.Mutex
	self    coord.Node
	nm      *coord.NetMap
	nmReady chan struct{}
	nmCh    chan struct{}   // closed on every netmap change
	live    context.Context // for talking to the coordinator; ends when the computer sleeps
	unlive  context.CancelFunc
	resumed time.Time      // when it last woke up
	orders  map[int64]bool // wake orders already carried out
	woken   int64          // coord.NetMap.Woken
	wokenCh chan struct{}
}

// QUICConfig is used for every peer connection.
var QUICConfig = &quic.Config{
	EnableDatagrams:         true,
	KeepAlivePeriod:         4 * time.Second,
	MaxIdleTimeout:          20 * time.Second,
	HandshakeIdleTimeout:    10 * time.Second,
	DisablePathMTUDiscovery: true,
	InitialPacketSize:       1232,
}

// Start joins the network.
func Start(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	if cfg.ControlURL == "" {
		return nil, errors.New("missing control URL")
	}
	cfg.ControlURL = strings.TrimRight(cfg.ControlURL, "/")
	priv, err := key.LoadOrCreate(filepath.Join(cfg.StateDir, "node.key"))
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp", &net.UDPAddr{Port: cfg.Port})
	if err != nil {
		return nil, err
	}
	udp.SetReadBuffer(4 << 20)
	udp.SetWriteBuffer(4 << 20)

	ctx, cancel := context.WithCancel(ctx)
	n := &Node{
		cfg:     cfg,
		priv:    priv,
		pub:     priv.Public(),
		hc:      &http.Client{Timeout: 40 * time.Second},
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		regKick: make(chan struct{}, 1),
		nmReady: make(chan struct{}),
		nmCh:    make(chan struct{}),
		wokenCh: make(chan struct{}, 1),
	}
	n.live, n.unlive = context.WithCancel(ctx)
	n.conn = newConn(priv, udp, cfg.Logf)
	n.conn.forceRelay = cfg.ForceRelay
	n.conn.debugLoss = cfg.DebugLoss
	n.conn.debugDrop = cfg.DebugDrop
	n.conn.localEPs = localEndpoints(udp.LocalAddr().(*net.UDPAddr).Port)
	n.conn.onObserved = func(a netip.AddrPort) {
		cfg.Logf("mesh: public endpoint is %s", a)
		n.kickRegister()
	}
	n.conn.start()

	resp, err := n.register()
	if err != nil {
		n.conn.Close()
		cancel()
		return nil, err
	}
	n.setupSTUN(resp.StunPort)

	rc, err := newRelayClient(cfg.ControlURL, priv, cfg.Logf, n.conn.onRelayPacket)
	if err != nil {
		n.conn.Close()
		cancel()
		return nil, err
	}
	n.conn.mu.Lock()
	n.conn.relay = rc
	n.conn.mu.Unlock()
	go rc.run(ctx, n.liveCtx)

	n.tr = &quic.Transport{Conn: n.conn}
	go n.registerLoop()
	go n.netmapLoop()
	go n.watchSleep()
	go func() {
		<-ctx.Done()
		n.tr.Close()
		n.conn.Close()
		close(n.done)
	}()
	cfg.Logf("mesh: joined as %s (%s) key %s", resp.Self.Name, resp.Self.IP, n.pub.Short())
	return n, nil
}

// Close leaves the network. Afterwards the UDP port is free again.
func (n *Node) Close() {
	n.cancel()
	<-n.done
}

// Key returns this node's public key.
func (n *Node) Key() key.Public { return n.pub }

// Self returns this node as the coordinator sees it.
func (n *Node) Self() coord.Node {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.self
}

func (n *Node) setupSTUN(port int) {
	u, err := url.Parse(n.cfg.ControlURL)
	if err != nil || port == 0 {
		return
	}
	ips, err := net.DefaultResolver.LookupNetIP(n.ctx, "ip4", u.Hostname())
	if err != nil || len(ips) == 0 {
		n.cfg.Logf("mesh: cannot resolve %s for STUN: %v", u.Hostname(), err)
		return
	}
	n.conn.mu.Lock()
	n.conn.stunAddr = netip.AddrPortFrom(ips[0].Unmap(), uint16(port))
	n.conn.mu.Unlock()
	n.conn.sendSTUN()
}

func (n *Node) kickRegister() {
	select {
	case n.regKick <- struct{}{}:
	default:
	}
}

func (n *Node) register() (*coord.RegisterResponse, error) {
	n.regMu.Lock()
	defer n.regMu.Unlock()
	req := coord.RegisterRequest{
		Name: n.cfg.Name,
		Key:  n.pub,
		OS:   runtime.GOOS,
		Host: n.cfg.Host,
		Time: time.Now().Unix(),
	}
	for _, ep := range n.conn.myEndpoints() {
		req.Endpoints = append(req.Endpoints, ep.String())
	}
	req.Sig = n.priv.Sign(req.SignedBytes())
	if n.cfg.Host {
		if req.Wake = wol.Local(); len(req.Wake) > 0 {
			req.WakeSig = n.priv.Sign(req.WakeSignedBytes())
		}
	}
	body, _ := json.Marshal(req)
	hr, _ := http.NewRequestWithContext(n.liveCtx(), http.MethodPost, n.cfg.ControlURL+"/api/register", bytes.NewReader(body))
	hr.Header.Set("Authorization", "Bearer "+n.cfg.AuthKey)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := n.hc.Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return nil, fmt.Errorf("register: %s: %s", resp.Status, strings.TrimSpace(b.String()))
	}
	var rr coord.RegisterResponse
	if err := json.NewDecoder(resp.Body).Decode(&rr); err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.self = rr.Self
	n.mu.Unlock()
	return &rr, nil
}

func (n *Node) registerLoop() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
			n.conn.sendSTUN()
			n.conn.mu.Lock()
			n.conn.localEPs = localEndpoints(n.conn.udp.LocalAddr().(*net.UDPAddr).Port)
			n.conn.mu.Unlock()
		case <-n.regKick:
		}
		if _, err := n.register(); err != nil && n.ctx.Err() == nil {
			n.cfg.Logf("mesh: register: %v", err)
			n.mu.Lock()
			early := !n.resumed.IsZero() && time.Since(n.resumed) < time.Minute
			n.mu.Unlock()
			if early { // the network takes a moment to come back, too
				time.AfterFunc(2*time.Second, n.kickRegister)
			}
		}
	}
}

func (n *Node) netmapLoop() {
	var since uint64
	for n.ctx.Err() == nil {
		u := fmt.Sprintf("%s/api/netmap?key=%s&since=%d", n.cfg.ControlURL, n.pub, since)
		live := n.liveCtx()
		hr, _ := http.NewRequestWithContext(live, http.MethodGet, u, nil)
		hr.Header.Set("Authorization", "Bearer "+n.cfg.AuthKey)
		resp, err := n.hc.Do(hr)
		if err != nil {
			if live.Err() == nil {
				n.cfg.Logf("mesh: netmap: %v", err)
				time.Sleep(2 * time.Second)
			}
			continue
		}
		if resp.StatusCode == http.StatusNotModified {
			resp.Body.Close()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			n.cfg.Logf("mesh: netmap: %s", resp.Status)
			if resp.StatusCode == http.StatusNotFound {
				n.kickRegister()
			}
			time.Sleep(2 * time.Second)
			continue
		}
		var nm coord.NetMap
		err = json.NewDecoder(resp.Body).Decode(&nm)
		resp.Body.Close()
		if err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		since = nm.Version
		n.applyNetMap(&nm)
	}
}

func (n *Node) applyNetMap(nm *coord.NetMap) {
	peers := map[key.Public][]netip.AddrPort{}
	for _, p := range nm.Peers {
		var eps []netip.AddrPort
		for _, e := range p.Endpoints {
			if ap, err := netip.ParseAddrPort(e); err == nil {
				eps = append(eps, ap)
			}
		}
		peers[p.Key] = eps
	}
	n.conn.setPeers(peers)
	n.mu.Lock()
	first := n.nm == nil
	seen := n.orders
	n.orders = map[int64]bool{}
	for _, o := range nm.Wake {
		if n.orders[o.ID] = true; !seen[o.ID] {
			go n.carryOut(o)
		}
	}
	if nm.Woken != 0 && nm.Woken != n.woken {
		n.woken = nm.Woken
		select {
		case n.wokenCh <- struct{}{}:
		default:
		}
	}
	n.nm = nm
	n.self = nm.Self
	close(n.nmCh)
	n.nmCh = make(chan struct{})
	n.mu.Unlock()
	if first {
		close(n.nmReady)
	}
}

// WaitNetMap blocks until the first network map arrived.
func (n *Node) WaitNetMap(ctx context.Context) error {
	select {
	case <-n.nmReady:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Changes returns a channel that is closed at the next netmap change.
func (n *Node) Changes() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.nmCh
}

// Peers returns the current peers.
func (n *Node) Peers() []coord.Node {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.nm == nil {
		return nil
	}
	return append([]coord.Node(nil), n.nm.Peers...)
}

// Peer looks a peer up by key.
func (n *Node) Peer(k key.Public) (coord.Node, bool) {
	for _, p := range n.Peers() {
		if p.Key == k {
			return p, true
		}
	}
	return coord.Node{}, false
}

// FindPeer looks a peer up by name, virtual IP or key (prefix).
func (n *Node) FindPeer(s string) (coord.Node, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range n.Peers() {
		if p.Name == s || p.IP == s || (len(s) >= 8 && strings.HasPrefix(p.Key.String(), s)) {
			return p, true
		}
	}
	return coord.Node{}, false
}

func (n *Node) isPeer(k key.Public) bool {
	_, ok := n.Peer(k)
	return ok
}

// Path reports how packets currently reach a peer.
func (n *Node) Path(k key.Public) PathInfo { return n.conn.pathInfo(k) }

// Dial opens a QUIC connection to a peer.
func (n *Node) Dial(ctx context.Context, peer key.Public, alpn string) (*quic.Conn, error) {
	if !n.isPeer(peer) {
		return nil, errors.New("unknown peer")
	}
	// Kick off hole punching right away so the handshake can already use a
	// direct path if one exists.
	n.conn.startDiscovery(peer, true)
	return n.tr.Dial(ctx, PeerAddr{peer}, clientTLS(n.priv, peer, alpn), QUICConfig)
}

// Listen accepts QUIC connections from peers. Call it once per node.
func (n *Node) Listen(alpn string) (*quic.Listener, error) {
	return n.tr.Listen(serverTLS(n.priv, alpn, n.isPeer), QUICConfig)
}

// RemoteKey returns the authenticated key of a connection's peer and checks
// it matches the path the packets came in on.
func RemoteKey(c *quic.Conn) (key.Public, error) {
	k, err := PeerKey(c.ConnectionState().TLS)
	if err != nil {
		return k, err
	}
	if pa, ok := c.RemoteAddr().(PeerAddr); ok && pa.Key != k {
		return k, errors.New("peer key does not match path")
	}
	return k, nil
}

// localEndpoints lists this machine's interface addresses with our port.
func localEndpoints(port int) []netip.AddrPort {
	var out []netip.AddrPort
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			pfx, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := pfx.Addr().Unmap()
			if ip.IsLinkLocalUnicast() || ip.IsLoopback() || ip.IsMulticast() {
				continue
			}
			// Skip our own virtual range and typical tunnel adapters' CGNAT.
			if ip.Is4() && ip.As4()[0] == 100 && ip.As4()[1]&0xc0 == 64 {
				continue
			}
			out = append(out, netip.AddrPortFrom(ip, uint16(port)))
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}
