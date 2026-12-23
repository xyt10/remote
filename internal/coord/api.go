// Package coord is the coordination server ("control plane"), the role the
// Tailscale coordination server plays:
//
//   - nodes register with their public key and an auth key, and get a name
//     and a virtual IP;
//   - every node long-polls the network map: the list of peers with their
//     public keys and candidate UDP endpoints;
//   - a STUN-like UDP responder tells nodes their public ip:port;
//   - a relay (like Tailscale's DERP) forwards end-to-end encrypted packets
//     between nodes that cannot reach each other directly.
//
// The coordinator never sees stream content: everything between nodes is
// QUIC (TLS 1.3) pinned to the node keys, and the relay only forwards opaque
// ciphertext.
package coord

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/wol"
)

// Node is a member of the network as seen in the network map.
type Node struct {
	Name      string     `json:"name"`
	Key       key.Public `json:"key"`
	IP        string     `json:"ip"`
	Endpoints []string   `json:"endpoints,omitempty"`
	OS        string     `json:"os,omitempty"`
	Host      bool       `json:"host"` // runs a streaming host
	Online    bool       `json:"online"`
	LastSeen  time.Time  `json:"last_seen"`
	Wake      []wol.Addr `json:"wake,omitempty"` // hosts: how to wake it, kept while it is away

	reqName string // name the node asked for (Name may carry a "-2" suffix)
}

// RegisterRequest is sent periodically by every node (it doubles as a
// heartbeat and endpoint update).
type RegisterRequest struct {
	Name      string     `json:"name"`
	Key       key.Public `json:"key"`
	Endpoints []string   `json:"endpoints"`
	OS        string     `json:"os"`
	Host      bool       `json:"host"`
	Time      int64      `json:"time"`
	Sig       []byte     `json:"sig"`

	// Signed apart from the rest, which older coordinators check without it.
	Wake    []wol.Addr `json:"wake,omitempty"`
	WakeSig []byte     `json:"wake_sig,omitempty"`
}

// WakeSignedBytes is the message covered by WakeSig.
func (r *RegisterRequest) WakeSignedBytes() []byte {
	b := []byte("remote-wake-v1\n" + r.Key.String() + "\n" + strconv.FormatInt(r.Time, 10))
	for _, a := range r.Wake {
		b = append(b, "\n"+a.MAC+" "+a.Net...)
	}
	return b
}

// SignedBytes is the message covered by Sig: every field, so a captured
// request cannot be replayed with other endpoints or flags.
func (r *RegisterRequest) SignedBytes() []byte {
	return []byte("remote-register-v2\n" + r.Key.String() + "\n" + r.Name + "\n" + strconv.FormatInt(r.Time, 10) +
		"\n" + r.OS + "\n" + strconv.FormatBool(r.Host) + "\n" + strings.Join(r.Endpoints, ","))
}

// RegisterResponse is returned by /api/register.
type RegisterResponse struct {
	Self     Node `json:"self"`
	StunPort int  `json:"stun_port"`
}

// NetMap is returned by /api/netmap.
type NetMap struct {
	Version  uint64 `json:"version"`
	Self     Node   `json:"self"`
	Peers    []Node `json:"peers"`
	StunPort int    `json:"stun_port"`

	// Wake asks this node to wake others on its local network.
	Wake []WakeOrder `json:"wake,omitempty"`
	// Woken is the ID of the order that asked to wake this node itself, if
	// that was a short while ago: someone is about to connect.
	Woken int64 `json:"woken,omitempty"`
}

// WakeOrder is part of the network map for a minute, so a node sees it more
// than once, always with the same ID.
type WakeOrder struct {
	ID    int64      `json:"id"`
	Name  string     `json:"name"`
	Addrs []wol.Addr `json:"addrs"`
}

// WakeRequest asks /api/wake to wake a host.
type WakeRequest struct {
	Key key.Public `json:"key"`
}

// WakeResponse names the nodes on the host's local network that are online
// and were asked to wake it. The coordinator helps, too, where it can.
type WakeResponse struct {
	Via         []string `json:"via"`
	Coordinator bool     `json:"coordinator"`
}

// Relay protocol.
//
// After an HTTP upgrade on /relay the server sends a 32 byte nonce, the client
// answers with its public key and a signature over relayAuthPrefix+nonce, and
// the server replies with one status byte (1 = ok). After that both sides
// exchange frames:
//
//	length u32 | type u8 | peer key [32] | payload
//
// FrameSend (client->server) carries the destination key, FrameRecv
// (server->client) carries the source key.
const (
	RelayUpgrade    = "remote-relay-v1"
	relayAuthPrefix = "remote-relay-auth-v1"

	FrameSend      = 1
	FrameRecv      = 2
	FrameKeepAlive = 3

	maxRelayFrame = 64 << 10
)

// RelayAuthMessage returns the bytes a client signs to authenticate.
func RelayAuthMessage(nonce []byte) []byte {
	return append([]byte(relayAuthPrefix), nonce...)
}

// WriteFrame writes one relay frame.
func WriteFrame(w io.Writer, typ byte, peer key.Public, payload []byte) error {
	buf := make([]byte, 4+1+32+len(payload))
	binary.BigEndian.PutUint32(buf, uint32(1+32+len(payload)))
	buf[4] = typ
	copy(buf[5:], peer[:])
	copy(buf[37:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one relay frame.
func ReadFrame(r io.Reader) (typ byte, peer key.Public, payload []byte, err error) {
	var hdr [4]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n < 33 || n > maxRelayFrame {
		err = fmt.Errorf("bad relay frame length %d", n)
		return
	}
	buf := make([]byte, n)
	if _, err = io.ReadFull(r, buf); err != nil {
		return
	}
	typ = buf[0]
	copy(peer[:], buf[1:33])
	payload = buf[33:]
	if typ == 0 {
		err = errors.New("bad relay frame type")
	}
	return
}
