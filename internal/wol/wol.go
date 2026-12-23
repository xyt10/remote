// Package wol wakes computers over the network (Wake-on-LAN). The network
// card of a sleeping computer, often also of one that is switched off, keeps
// listening for a "magic packet" with its own hardware address. The packet
// is a broadcast, so it has to come from the same local network.
package wol

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Addr is where a computer can be woken: a network card and the network it
// is plugged into.
type Addr struct {
	MAC string `json:"mac"`
	Net string `json:"net"` // such as 192.168.1.0/24
}

// MaxAddrs is how many addresses one computer may have.
const MaxAddrs = 8

func (a Addr) parse() (net.HardwareAddr, netip.Prefix, error) {
	mac, err := net.ParseMAC(a.MAC)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	if len(mac) != 6 {
		return nil, netip.Prefix{}, errors.New("not an Ethernet address")
	}
	p, err := netip.ParsePrefix(a.Net)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	if !p.Addr().Is4() {
		return nil, netip.Prefix{}, errors.New("not an IPv4 network")
	}
	return mac, p.Masked(), nil
}

// Clean returns the valid ones among addrs, in their usual spelling.
func Clean(addrs []Addr) []Addr {
	var out []Addr
	for _, a := range addrs {
		mac, p, err := a.parse()
		if err != nil {
			continue
		}
		if out = append(out, Addr{MAC: mac.String(), Net: p.String()}); len(out) == MaxAddrs {
			break
		}
	}
	return out
}

// link is a network this computer is on.
type link struct {
	mac  net.HardwareAddr
	ip   netip.Addr
	pfx  netip.Prefix
	name string
}

var links = systemLinks // replaced in tests

func systemLinks() []link {
	var out []link
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 || len(ifc.HardwareAddr) != 6 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || !p.Addr().Is4() || p.Addr().IsLinkLocalUnicast() || p.Bits() > 30 {
				continue
			}
			out = append(out, link{mac: ifc.HardwareAddr, ip: p.Addr(), pfx: p.Masked(), name: ifc.Name})
		}
	}
	return out
}

// virtual networks end inside this computer: no packet arrives there from
// outside.
var virtual = []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "vnic", "bridge", "utun", "tailscale", "zt", "vEthernet (Default Switch)", "vEthernet (WSL"}

// realLinks are the links that lead out of this computer.
func realLinks() []link {
	var out []link
next:
	for _, l := range links() {
		for _, v := range virtual {
			if strings.HasPrefix(l.name, v) {
				continue next
			}
		}
		out = append(out, l)
	}
	return out
}

// Local lists where this computer can be woken.
func Local() []Addr {
	var out []Addr
	for _, l := range realLinks() {
		out = append(out, Addr{MAC: l.mac.String(), Net: l.pfx.String()})
	}
	return Clean(out)
}

// Near tells whether a computer with this address (an IP, with or without a
// port) is on the network of one of addrs.
func Near(addrs []Addr, endpoint string) bool {
	ip, err := netip.ParseAddr(endpoint)
	if err != nil {
		ap, err := netip.ParseAddrPort(endpoint)
		if err != nil {
			return false
		}
		ip = ap.Addr()
	}
	for _, a := range addrs {
		if _, p, err := a.parse(); err == nil && p.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

// Packet is the magic packet for a network card: six times 0xFF and then its
// address sixteen times.
func Packet(mac net.HardwareAddr) []byte {
	return append(bytes.Repeat([]byte{0xFF}, 6), bytes.Repeat(mac, 16)...)
}

var (
	ports  = []int{9, 7} // the card looks at the content only; these are customary
	rounds = 3           // there is no answer, so say it more than once
)

func broadcast(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	for i := p.Bits(); i < 32; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	return netip.AddrFrom4(b)
}

// ErrNotNear means that this computer is on none of the networks.
var ErrNotNear = errors.New("not on the same local network")

// Send broadcasts magic packets on those of our networks that addrs name.
func Send(addrs []Addr) error {
	sent := false
	var last error = ErrNotNear
	for _, l := range realLinks() {
		var packets [][]byte
		for _, a := range addrs {
			if mac, p, err := a.parse(); err == nil && p.Overlaps(l.pfx) {
				packets = append(packets, Packet(mac))
			}
		}
		if len(packets) == 0 {
			continue
		}
		// Bound to the address, so 255.255.255.255 leaves on this network.
		c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(l.ip, 0)))
		if err != nil {
			last = err
			continue
		}
		for i := range rounds {
			if i > 0 {
				time.Sleep(100 * time.Millisecond)
			}
			for _, pkt := range packets {
				for _, dst := range []netip.Addr{broadcast(l.pfx), netip.AddrFrom4([4]byte{255, 255, 255, 255})} {
					for _, port := range ports {
						if _, err := c.WriteToUDPAddrPort(pkt, netip.AddrPortFrom(dst, uint16(port))); err != nil {
							last = err
						} else {
							sent = true
						}
					}
				}
			}
		}
		c.Close()
	}
	if sent {
		return nil
	}
	return last
}
