package mesh

import (
	"context"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/disco"
	"github.com/xyt10/remote/internal/key"
)

const testALPN = "remote-test"

func startCoord(t *testing.T, ctx context.Context) string {
	t.Helper()
	srv := coord.NewServer("secret", "")
	srv.Logf = testLogf(t)
	var addr string
	for range 50 { // a port that is free for TCP and UDP
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = ln.Addr().String()
		pc, err := net.ListenPacket("udp", addr)
		ln.Close()
		if err == nil {
			pc.Close()
			break
		}
	}
	go func() {
		if err := srv.ListenAndServe(ctx, addr, "", ""); err != nil {
			srv.Logf("coord: %v", err)
		}
	}()
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return "http://" + addr
}

func startNode(t *testing.T, ctx context.Context, url, name string, forceRelay bool) *Node {
	t.Helper()
	n, err := Start(ctx, Config{ControlURL: url, AuthKey: "secret", Name: name, StateDir: t.TempDir(), ForceRelay: forceRelay, Logf: testLogf(t)})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func waitPeer(t *testing.T, n *Node, name string) coord.Node {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := n.FindPeer(name); ok {
			return p
		}
		select {
		case <-n.Changes():
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatalf("peer %s never appeared", name)
	return coord.Node{}
}

func runEcho(t *testing.T, forceRelay bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url := startCoord(t, ctx)
	a := startNode(t, ctx, url, "alpha", forceRelay)
	b := startNode(t, ctx, url, "beta", forceRelay)
	defer a.Close()
	defer b.Close()
	pb := waitPeer(t, a, "beta")
	waitPeer(t, b, "alpha")

	ln, err := b.Listen(testALPN)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, err := ln.Accept(ctx)
		if err != nil {
			return
		}
		if k, err := RemoteKey(c); err != nil || k != a.Key() {
			t.Errorf("RemoteKey = %v, %v", k, err)
		}
		s, err := c.AcceptStream(ctx)
		if err != nil {
			return
		}
		io.Copy(s, s)
	}()

	c, err := a.Dial(ctx, pb.Key, testALPN)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	msg := make([]byte, 200_000)
	for i := range msg {
		msg[i] = byte(i)
	}
	go s.Write(msg)
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(s, got); err != nil {
		t.Fatal(err)
	}
	for i := range got {
		if got[i] != msg[i] {
			t.Fatalf("mismatch at %d", i)
		}
	}
	if !forceRelay {
		deadline := time.Now().Add(5 * time.Second)
		for !a.Path(pb.Key).Direct && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if !a.Path(pb.Key).Direct {
			t.Fatal("no direct path found")
		}
		t.Logf("path: %+v", a.Path(pb.Key))
	} else if a.Path(pb.Key).Direct {
		t.Fatal("direct path used despite ForceRelay")
	}
}

func TestDirect(t *testing.T) { runEcho(t, false) }
func TestRelay(t *testing.T)  { runEcho(t, true) }

// testLogf logs to the test until it ends; background goroutines that log
// after the test returned would otherwise panic.
func testLogf(t *testing.T) func(string, ...any) {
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

// Two hosts take turns on one port on macOS (cmd/remote/login_darwin.go).
func TestCloseFreesPort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := startCoord(t, ctx)
	port := 0
	for range 3 {
		n, err := Start(ctx, Config{ControlURL: url, AuthKey: "secret", Name: "a", StateDir: t.TempDir(), Port: port, Logf: testLogf(t)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.Listen("test"); err != nil {
			t.Fatal(err)
		}
		port = n.conn.udp.LocalAddr().(*net.UDPAddr).Port
		closed := make(chan struct{})
		go func() { n.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("Close does not return")
		}
	}
}

// Others may still send to a node's port when it starts again (hosts have a
// fixed one). Only the race detector sees what goes wrong here.
func TestPacketsDuringStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := startCoord(t, ctx)
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	free, err := net.ListenUDP("udp", nil)
	if err != nil {
		t.Fatal(err)
	}
	port := free.LocalAddr().(*net.UDPAddr).Port
	free.Close()
	priv, err := key.LoadOrCreate(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	pkt := disco.Encode(&disco.Message{Type: disco.TypeStunResponse, TxID: disco.NewTxID(), Addr: netip.MustParseAddrPort("192.0.2.1:1")}, priv)
	stop, stopped := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-stopped }()
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				c.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
			}
		}
	}()
	for range 25 {
		n, err := Start(ctx, Config{ControlURL: url, AuthKey: "secret", Name: "a", StateDir: t.TempDir(), Port: port, Logf: testLogf(t)})
		if err != nil {
			t.Fatal(err)
		}
		n.Close()
	}
}

// After sleeping, a node must be back at once: not when requests from before
// have timed out.
func TestResume(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := startCoord(t, ctx)
	relays := make(chan struct{}, 10)
	lg := testLogf(t)
	a, err := Start(ctx, Config{ControlURL: url, AuthKey: "secret", Name: "a", StateDir: t.TempDir(), Logf: func(f string, v ...any) {
		lg(f, v...)
		if strings.HasPrefix(f, "relay: connected") {
			relays <- struct{}{}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	relay := func() {
		t.Helper()
		select {
		case <-relays:
		case <-time.After(5 * time.Second):
			t.Fatal("no connection to the relay")
		}
	}
	relay()
	if err := a.WaitNetMap(ctx); err != nil {
		t.Fatal(err)
	}
	old := a.liveCtx()
	a.resume()
	if old.Err() == nil || a.liveCtx().Err() != nil {
		t.Fatal("requests from before go on")
	}
	relay()
	b, err := Start(ctx, Config{ControlURL: url, AuthKey: "secret", Name: "b", StateDir: t.TempDir(), Logf: lg})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, ok := a.FindPeer("b"); ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no news from the coordinator")
		}
	}
}
