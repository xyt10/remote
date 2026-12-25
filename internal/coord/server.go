package coord

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xyt10/remote/internal/disco"
	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/wol"
)

// OnlineTimeout is how long after its last heartbeat a node counts as online.
const OnlineTimeout = 45 * time.Second

// Server is the coordination server.
type Server struct {
	AuthKey   string
	StatePath string // optional JSON file to persist node names/IPs
	Logf      func(format string, args ...any)

	mu       sync.Mutex
	nodes    map[key.Public]*Node
	nextIP   uint32
	version  uint64
	changed  chan struct{} // closed and replaced whenever the netmap changes
	relays   map[key.Public]*relayConn
	stunPort int
	wakes    map[key.Public]*wake // by the host to wake
}

// wake is the last request to wake a host.
type wake struct {
	order   WakeOrder
	asked   time.Time
	helpers map[key.Public]bool
}

const (
	wakeOrderFor = time.Minute     // how long helpers are told
	wokenFor     = 5 * time.Minute // how long the host is told why it is awake
)

type persisted struct {
	NextIP uint32  `json:"next_ip"`
	Nodes  []*Node `json:"nodes"`
}

// NewServer returns a server; call Load to restore state.
func NewServer(authKey, statePath string) *Server {
	return &Server{
		AuthKey:   authKey,
		StatePath: statePath,
		Logf:      log.Printf,
		nodes:     map[key.Public]*Node{},
		nextIP:    1,
		version:   1,
		changed:   make(chan struct{}),
		relays:    map[key.Public]*relayConn{},
		wakes:     map[key.Public]*wake{},
	}
}

// Load restores persisted state, if any.
func (s *Server) Load() error {
	if s.StatePath == "" {
		return nil
	}
	b, err := os.ReadFile(s.StatePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range p.Nodes {
		n.Online = false
		n.Endpoints = nil
		s.nodes[n.Key] = n
	}
	if p.NextIP > s.nextIP {
		s.nextIP = p.NextIP
	}
	return nil
}

func (s *Server) saveLocked() {
	if s.StatePath == "" {
		return
	}
	p := persisted{NextIP: s.nextIP}
	for _, n := range s.nodes {
		c := *n
		c.Endpoints = nil
		p.Nodes = append(p.Nodes, &c)
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	tmp := s.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		os.Rename(tmp, s.StatePath)
	}
}

func (s *Server) bumpLocked() {
	s.version++
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Server) authorized(r *http.Request) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.AuthKey)) == 1
}

// Handler returns the HTTP handler (API + relay).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/register", s.handleRegister)
	mux.HandleFunc("/api/netmap", s.handleNetMap)
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/wake", s.handleWake)
	mux.HandleFunc("/relay", s.handleRelay)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	return mux
}

func (s *Server) allocIPLocked() string {
	n := s.nextIP
	s.nextIP++
	// 100.64.0.0/10, the same CGNAT range Tailscale uses.
	return fmt.Sprintf("100.%d.%d.%d", 64+(n>>16)&63, (n>>8)&255, n&255)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "bad auth key", http.StatusUnauthorized)
		return
	}
	var req RegisterRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if d := time.Since(time.Unix(req.Time, 0)); d > 5*time.Minute || d < -5*time.Minute {
		http.Error(w, "clock skew too large", http.StatusBadRequest)
		return
	}
	if !req.Key.Verify(req.SignedBytes(), req.Sig) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	if len(req.Wake) > 0 && !req.Key.Verify(req.WakeSignedBytes(), req.WakeSig) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	wake := wol.Clean(req.Wake)
	name := sanitizeName(req.Name)
	var eps []string
	for _, e := range req.Endpoints {
		if ap, err := netip.ParseAddrPort(e); err == nil && len(eps) < 16 {
			eps = append(eps, ap.String())
		}
	}
	sort.Strings(eps)

	s.mu.Lock()
	n, ok := s.nodes[req.Key]
	changed := false
	if !ok {
		n = &Node{Key: req.Key, IP: s.allocIPLocked()}
		s.nodes[req.Key] = n
		changed = true
		s.Logf("coord: new node %s (%s)", name, req.Key.Short())
	}
	// Compare with the name the node asked for: the name it got may have a
	// "-2" suffix, and must not be recomputed on every heartbeat.
	if n.reqName != name || n.Name == "" {
		n.reqName = name
		if u := s.uniqueNameLocked(name, req.Key); u != n.Name {
			n.Name = u
			changed = true
		}
	}
	if !n.Online || n.OS != req.OS || n.Host != req.Host || strings.Join(n.Endpoints, ",") != strings.Join(eps, ",") {
		changed = true
	}
	n.OS, n.Host, n.Endpoints, n.Online, n.LastSeen = req.OS, req.Host, eps, true, time.Now()
	if len(wake) > 0 && !slices.Equal(n.Wake, wake) {
		n.Wake = wake
		changed = true
	}
	if changed {
		s.bumpLocked()
		s.saveLocked()
	}
	resp := RegisterResponse{Self: *n, StunPort: s.stunPort}
	s.mu.Unlock()
	writeJSON(w, resp)
}

func (s *Server) uniqueNameLocked(name string, self key.Public) string {
	taken := func(c string) bool {
		for k, n := range s.nodes {
			if k != self && n.Name == c {
				return true
			}
		}
		return false
	}
	if !taken(name) {
		return name
	}
	for i := 2; ; i++ {
		if c := name + "-" + strconv.Itoa(i); !taken(c) {
			return c
		}
	}
}

func sanitizeName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '.':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "node"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

func (s *Server) handleNetMap(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "bad auth key", http.StatusUnauthorized)
		return
	}
	self, err := key.ParsePublic(r.URL.Query().Get("key"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		me, ok := s.nodes[self]
		if !ok {
			s.mu.Unlock()
			http.Error(w, "node not registered", http.StatusNotFound)
			return
		}
		if s.version != since {
			nm := NetMap{Version: s.version, Self: *me, StunPort: s.stunPort}
			for k, n := range s.nodes {
				if k != self {
					nm.Peers = append(nm.Peers, *n)
				}
			}
			for k, w := range s.wakes {
				if w.helpers[self] && time.Since(w.asked) < wakeOrderFor {
					nm.Wake = append(nm.Wake, w.order)
				}
				if k == self && time.Since(w.asked) < wokenFor {
					nm.Woken = w.order.ID
				}
			}
			s.mu.Unlock()
			sort.Slice(nm.Peers, func(i, j int) bool { return nm.Peers[i].Name < nm.Peers[j].Name })
			writeJSON(w, nm)
			return
		}
		ch := s.changed
		s.mu.Unlock()
		select {
		case <-ch:
		case <-timer.C:
			w.WriteHeader(http.StatusNotModified)
			return
		case <-r.Context().Done():
			return
		}
	}
}

// handleNodes lists every node, for `remote peers`. It is read only, so the
// caller does not have to join the network to look at it.
func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "bad auth key", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	nodes := make([]Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		nodes = append(nodes, *n)
	}
	s.mu.Unlock()
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	writeJSON(w, nodes)
}

// handleWake wakes a host that is asleep or switched off. The packet that
// does it must come from the host's own local network, so everyone who is
// online there is asked to send it.
func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "bad auth key", http.StatusUnauthorized)
		return
	}
	var req WakeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	n := s.nodes[req.Key]
	if n == nil || len(n.Wake) == 0 {
		s.mu.Unlock()
		http.Error(w, "do not know how to wake this one", http.StatusNotFound)
		return
	}
	now := time.Now()
	wk := &wake{asked: now, helpers: map[key.Public]bool{}, order: WakeOrder{ID: now.UnixNano(), Name: n.Name, Addrs: n.Wake}}
	resp := WakeResponse{Via: []string{}}
	for k, p := range s.nodes {
		if k != req.Key && p.Online && slices.ContainsFunc(p.Endpoints, func(ep string) bool { return wol.Near(n.Wake, ep) }) {
			wk.helpers[k] = true
			resp.Via = append(resp.Via, p.Name)
		}
	}
	s.wakes[req.Key] = wk
	s.bumpLocked()
	s.mu.Unlock()
	sort.Strings(resp.Via)
	resp.Coordinator = wol.Send(wk.order.Addrs) == nil
	s.Logf("coord: waking %s, by way of %v (and from here: %v)", wk.order.Name, resp.Via, resp.Coordinator)
	writeJSON(w, resp)
}

// expireLoop marks nodes offline when their heartbeat stops.
func (s *Server) expireLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.mu.Lock()
		changed := false
		for _, n := range s.nodes {
			if n.Online && time.Since(n.LastSeen) > OnlineTimeout {
				n.Online = false
				n.Endpoints = nil
				changed = true
				s.Logf("coord: node %s went offline", n.Name)
			}
		}
		if changed {
			s.bumpLocked()
		}
		s.mu.Unlock()
	}
}

func (s *Server) isKnown(k key.Public) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.nodes[k]
	return ok
}

// ---- relay (DERP-like) ----

type relayConn struct {
	key  key.Public
	send chan []byte // encoded frames
}

func (s *Server) handleRelay(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), RelayUpgrade) {
		http.Error(w, "upgrade required", http.StatusUpgradeRequired)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\n\r\n", RelayUpgrade)
	nonce := make([]byte, 32)
	rand.Read(nonce)
	brw.Write(nonce)
	if err := brw.Flush(); err != nil {
		return
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var auth [96]byte
	if _, err := io.ReadFull(brw.Reader, auth[:]); err != nil {
		return
	}
	pub, _ := key.FromSlice(auth[:32])
	if !pub.Verify(RelayAuthMessage(nonce), auth[32:]) || !s.isKnown(pub) {
		c.Write([]byte{0})
		return
	}
	if _, err := c.Write([]byte{1}); err != nil {
		return
	}
	c.SetDeadline(time.Time{})

	rc := &relayConn{key: pub, send: make(chan []byte, 512)}
	s.mu.Lock()
	if old := s.relays[pub]; old != nil {
		close(old.send)
	}
	s.relays[pub] = rc
	s.mu.Unlock()
	s.Logf("relay: %s connected from %s", pub.Short(), c.RemoteAddr())
	defer func() {
		s.mu.Lock()
		if s.relays[pub] == rc {
			delete(s.relays, pub)
			close(rc.send)
		}
		s.mu.Unlock()
	}()

	// Writer.
	go func() {
		bw := bufio.NewWriterSize(c, 64<<10)
		ka := time.NewTicker(20 * time.Second)
		defer ka.Stop()
		for {
			select {
			case f, ok := <-rc.send:
				if !ok {
					c.Close()
					return
				}
				bw.Write(f)
				for n := len(rc.send); n > 0; n-- { // batch
					if f, ok = <-rc.send; ok {
						bw.Write(f)
					}
				}
			case <-ka.C:
				WriteFrame(bw, FrameKeepAlive, key.Public{}, nil)
			}
			c.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if bw.Flush() != nil {
				c.Close()
				return
			}
		}
	}()

	// Reader.
	for {
		typ, dst, payload, err := ReadFrame(brw.Reader)
		if err != nil {
			return
		}
		if typ != FrameSend {
			continue
		}
		s.mu.Lock()
		peer := s.relays[dst]
		var frame []byte
		if peer != nil {
			frame = encodeFrame(FrameRecv, pub, payload)
			select {
			case peer.send <- frame:
			default: // drop, like a congested UDP path
			}
		}
		s.mu.Unlock()
	}
}

func encodeFrame(typ byte, k key.Public, payload []byte) []byte {
	var b strings.Builder
	WriteFrame(&b, typ, k, payload)
	return []byte(b.String())
}

// ---- STUN-like endpoint discovery ----

// serveSTUN answers until pc is closed.
func (s *Server) serveSTUN(pc *net.UDPConn) {
	priv := key.NewPrivate() // throwaway signing key
	buf := make([]byte, 1500)
	for {
		n, src, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		m, err := disco.Decode(buf[:n])
		if err != nil || m.Type != disco.TypeStunRequest {
			continue
		}
		src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
		resp := disco.Encode(&disco.Message{Type: disco.TypeStunResponse, TxID: m.TxID, Addr: src}, priv)
		pc.WriteToUDPAddrPort(resp, src)
	}
}

// ListenAndServe runs the HTTP API/relay on addr (TCP) and the STUN responder
// on the same port number over UDP.
func (s *Server) ListenAndServe(ctx context.Context, addr, certFile, keyFile string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	host, _, _ := net.SplitHostPort(addr)
	uc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(host), Port: port})
	if err != nil {
		ln.Close()
		return err
	}
	s.mu.Lock()
	s.stunPort = port
	s.mu.Unlock()
	defer uc.Close() // waits until the port is free
	go s.serveSTUN(uc)
	go s.expireLoop(ctx)
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	s.Logf("coord: listening on %s (tcp: api+relay, udp: stun)", ln.Addr())
	if certFile != "" {
		err = srv.ServeTLS(ln, certFile, keyFile)
	} else {
		err = srv.Serve(ln)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
