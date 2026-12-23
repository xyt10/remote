package wol

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestPacket(t *testing.T) {
	mac := net.HardwareAddr{1, 2, 3, 4, 5, 6}
	p := Packet(mac)
	if len(p) != 102 || !bytes.Equal(p[:6], []byte{255, 255, 255, 255, 255, 255}) || !bytes.Equal(p[96:], mac) || bytes.Count(p, mac) != 16 {
		t.Fatalf("% x", p)
	}
}

func TestBroadcast(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.0/24": "192.168.1.255", "10.0.0.0/8": "10.255.255.255", "172.16.4.0/22": "172.16.7.255", "192.168.1.128/25": "192.168.1.255",
	} {
		if got := broadcast(netip.MustParsePrefix(in)).String(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestCleanAndNear(t *testing.T) {
	a := Clean([]Addr{
		{"AA-BB-CC-DD-EE-FF", "192.168.1.77/24"},
		{"aa:bb", "192.168.1.0/24"}, {"aa:bb:cc:dd:ee:ff", "nonsense"}, {"aa:bb:cc:dd:ee:ff", "fe80::/64"},
		{"00:11:22:33:44:55:66:77", "192.168.1.0/24"},
	})
	if len(a) != 1 || a[0] != (Addr{"aa:bb:cc:dd:ee:ff", "192.168.1.0/24"}) {
		t.Fatalf("%v", a)
	}
	for ep, want := range map[string]bool{"192.168.1.5:41641": true, "192.168.1.5": true, "192.168.2.5:41641": false, "[fe80::1]:5": false, "": false} {
		if Near(a, ep) != want {
			t.Errorf("Near(%q) = %v", ep, !want)
		}
	}
	if n := len(Clean(bytes2addrs(20))); n != MaxAddrs {
		t.Errorf("%d addresses", n)
	}
}

func bytes2addrs(n int) (out []Addr) {
	for i := range n {
		out = append(out, Addr{net.HardwareAddr{0, 0, 0, 0, 0, byte(i)}.String(), "10.0.0.0/8"})
	}
	return
}

// The packet really goes out as a broadcast: another socket on this network
// hears it.
func TestSend(t *testing.T) {
	ls := realLinks()
	if len(ls) == 0 {
		t.Skip("no local network here")
	}
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	old := ports
	defer func() { ports = old }()
	ports = []int{c.LocalAddr().(*net.UDPAddr).Port}

	mac := net.HardwareAddr{2, 0, 0, 0xAB, 0xCD, 0xEF}
	if err := Send([]Addr{{mac.String(), ls[0].pfx.String()}}); err != nil {
		t.Fatalf("%v (networks: %v)", err, ls)
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 200)
	n, from, err := c.ReadFrom(buf)
	if err != nil {
		t.Fatalf("nothing heard on %v: %v", ls[0].pfx, err)
	}
	if !bytes.Equal(buf[:n], Packet(mac)) {
		t.Fatalf("from %v: % x", from, buf[:n])
	}
	if err := Send([]Addr{{mac.String(), "203.0.113.0/24"}}); !errors.Is(err, ErrNotNear) {
		t.Fatalf("a network we are not on: %v", err)
	}
}

// A container network with the host's addresses is not the host's network:
// sending there must not count as having reached it.
func TestSendSkipsVirtual(t *testing.T) {
	old := links
	defer func() { links = old }()
	mac := net.HardwareAddr{2, 0, 0, 0, 0, 1}
	links = func() []link {
		return []link{{mac: mac, ip: netip.MustParseAddr("127.0.0.1"), pfx: netip.MustParsePrefix("172.17.0.0/16"), name: "docker0"}}
	}
	if err := Send([]Addr{{mac.String(), "172.17.0.0/16"}}); !errors.Is(err, ErrNotNear) {
		t.Errorf("%v, want ErrNotNear", err)
	}
}
