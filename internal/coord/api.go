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
