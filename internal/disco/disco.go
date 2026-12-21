// Package disco implements the small signed messages that nodes exchange to
// discover direct UDP paths to each other (NAT traversal), modelled on
// Tailscale's "disco" protocol.
//
//	Ping        "are you there?" sent to every candidate endpoint of a peer
//	Pong        reply to a ping, carrying the source address the ping came from
//	CallMeMaybe sent through the relay: "here are my endpoints, ping me now"
//	            so both sides punch holes in their NATs at the same time
//	StunRequest / StunResponse  ask the coordinator "what is my public ip:port"
//
// Wire format:
//
//	magic(4) | type(1) | sender key(32) | txid(12) | body | signature(64)
//
// The magic starts with a zero byte, which can never be the first byte of a
// QUIC packet (QUIC always sets the 0x40 "fixed bit"), so disco and QUIC
// packets can share one UDP socket.
package disco

import (
	"crypto/rand"
	"errors"
	"net/netip"

	"github.com/xyt10/remote/internal/key"
)

// Magic prefixes every disco packet.
var Magic = [4]byte{0x00, 'R', 'M', 'D'}

// Type is a disco message type.
type Type byte

const (
	TypePing         Type = 1
	TypePong         Type = 2
	TypeCallMeMaybe  Type = 3
	TypeStunRequest  Type = 4
	TypeStunResponse Type = 5
)

func (t Type) String() string {
	switch t {
	case TypePing:
		return "ping"
	case TypePong:
		return "pong"
	case TypeCallMeMaybe:
		return "call-me-maybe"
	case TypeStunRequest:
		return "stun-req"
	case TypeStunResponse:
		return "stun-resp"
	}
	return "unknown"
}

// TxID identifies a request/response pair.
type TxID [12]byte

// NewTxID returns a random transaction id.
func NewTxID() TxID {
	var t TxID
	rand.Read(t[:])
	return t
}

const headerLen = 4 + 1 + 32 + 12
const sigLen = 64

// Message is a decoded disco packet.
type Message struct {
	Type   Type
	Sender key.Public
	TxID   TxID
	// Addr is the observed source address (Pong, StunResponse).
	Addr netip.AddrPort
	// Endpoints is the sender's candidate list (CallMeMaybe).
	Endpoints []netip.AddrPort
}

// IsDisco reports whether pkt looks like a disco packet.
func IsDisco(pkt []byte) bool {
	return len(pkt) >= headerLen+sigLen && [4]byte(pkt[:4]) == Magic
}

// Encode serializes and signs m with priv.
func Encode(m *Message, priv key.Private) []byte {
	b := make([]byte, 0, 256)
	b = append(b, Magic[:]...)
	b = append(b, byte(m.Type))
	pub := priv.Public()
	b = append(b, pub[:]...)
	b = append(b, m.TxID[:]...)
	switch m.Type {
	case TypePong, TypeStunResponse:
		b = appendAddr(b, m.Addr)
	case TypeCallMeMaybe:
		n := min(len(m.Endpoints), 32)
		b = append(b, byte(n))
		for _, ep := range m.Endpoints[:n] {
			b = appendAddr(b, ep)
		}
	}
	return append(b, priv.Sign(b)...)
}

// Decode parses pkt and verifies its signature. Responses from the
// coordinator (StunResponse) are signed with a throwaway key, so callers must
// match them by TxID and source address instead of by Sender.
func Decode(pkt []byte) (*Message, error) {
	if !IsDisco(pkt) {
		return nil, errors.New("not a disco packet")
	}
	signed, sig := pkt[:len(pkt)-sigLen], pkt[len(pkt)-sigLen:]
	m := &Message{Type: Type(pkt[4])}
	copy(m.Sender[:], pkt[5:37])
	copy(m.TxID[:], pkt[37:49])
	if !m.Sender.Verify(signed, sig) {
		return nil, errors.New("bad disco signature")
	}
	body := signed[headerLen:]
	var err error
	switch m.Type {
	case TypePing, TypeStunRequest:
	case TypePong, TypeStunResponse:
		m.Addr, _, err = readAddr(body)
	case TypeCallMeMaybe:
		if len(body) < 1 {
			return nil, errors.New("short call-me-maybe")
		}
		n := int(body[0])
		body = body[1:]
		for i := 0; i < n && err == nil; i++ {
			var ep netip.AddrPort
			ep, body, err = readAddr(body)
			if err == nil {
				m.Endpoints = append(m.Endpoints, ep)
			}
		}
	default:
		return nil, errors.New("unknown disco type")
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func appendAddr(b []byte, a netip.AddrPort) []byte {
	ab, _ := a.MarshalBinary()
	b = append(b, byte(len(ab)))
	return append(b, ab...)
}

func readAddr(b []byte) (netip.AddrPort, []byte, error) {
	var a netip.AddrPort
	if len(b) < 1 || len(b) < 1+int(b[0]) {
		return a, nil, errors.New("short addr")
	}
	n := int(b[0])
	err := a.UnmarshalBinary(b[1 : 1+n])
	return a, b[1+n:], err
}
