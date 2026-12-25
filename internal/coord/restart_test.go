package coord

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"testing"
	"time"
)

// Both ports are free again when ListenAndServe returns.
func TestRestartOnSamePort(t *testing.T) {
	addr := freeAddr(t)
	for i := range 300 {
		ctx, cancel := context.WithCancel(context.Background())
		srv := NewServer("k", "")
		up := make(chan struct{})
		srv.Logf = func(string, ...any) { close(up) } // "listening on"
		done := make(chan error, 1)
		go func() { done <- srv.ListenAndServe(ctx, addr, "", "") }()
		select {
		case <-up:
		case err := <-done:
			cancel()
			t.Fatalf("start %d: %v", i, err)
		case <-time.After(5 * time.Second):
			t.Fatal("does not start")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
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
