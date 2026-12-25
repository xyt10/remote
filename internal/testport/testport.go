// Package testport finds ports for tests.
package testport

import (
	"fmt"
	"math/rand/v2"
	"net"
	"testing"
)

// Free returns a local address whose port is free for TCP and for UDP: the
// coordinator uses both.
func Free(t testing.TB) string {
	t.Helper()
	var err error
	for range 200 {
		// Windows keeps whole ranges of ports for itself. The system hands
		// out ports in a row, which may all be in such a range.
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
