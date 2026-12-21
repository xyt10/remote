// Package stream defines the protocol between a streaming host and a client,
// the part Sunshine and Moonlight agree on:
//
//   - a QUIC bidirectional "control" stream carrying length prefixed JSON
//     (hello, pairing, start, keyframe requests, pings);
//   - QUIC unreliable datagrams carrying video frames (split into shards and
//     protected with Reed-Solomon forward error correction, like Moonlight)
//     and audio packets;
//   - a QUIC unidirectional stream carrying input events from the client
//     (keyboard, mouse, scroll, gamepad).
package stream

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"github.com/xyt10/remote/internal/key"
)

// ALPN identifies the streaming protocol in the QUIC handshake.
const ALPN = "remote-stream/1"

// Version is the protocol version exchanged in Hello.
const Version = 1

// Msg is a control message. Only the fields relevant to Type are set.
type Msg struct {
	Type string `json:"type"`

	// hello
	Name    string   `json:"name,omitempty"`
	Version int      `json:"version,omitempty"`
	Paired  bool     `json:"paired,omitempty"`
	Screen  *Size    `json:"screen,omitempty"`
	Codecs  []string `json:"codecs,omitempty"`

	// pair_pin / pair_result
	Proof string `json:"proof,omitempty"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`

	// start / started
	Video *VideoParams `json:"video,omitempty"`
	Audio bool         `json:"audio,omitempty"`

	// ping / pong (client clock, echoed back)
	T int64 `json:"t,omitempty"`
}

// Size is a pixel size.
type Size struct {
	W int `json:"w"`
	H int `json:"h"`
}

// VideoParams are the stream settings the client asks for.
type VideoParams struct {
	Codec       string `json:"codec"` // "h264" or "jpeg"
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	FPS         int    `json:"fps"`
	BitrateKbps int    `json:"bitrate_kbps"`
	Quality     int    `json:"quality,omitempty"` // jpeg 1..100
}

// Message types.
const (
	MsgHello      = "hello"
	MsgPairStart  = "pair_start"  // client: please show a PIN on the host
	MsgPairPin    = "pair_pin"    // client: proof of the PIN
	MsgPairResult = "pair_result" // host
	MsgStart      = "start"       // client
	MsgStarted    = "started"     // host
	MsgStop       = "stop"
	MsgIDR        = "idr" // client: I lost frames, send a keyframe
	MsgPing       = "ping"
	MsgPong       = "pong"
	MsgError      = "error"
)

// WriteMsg writes a length prefixed JSON message.
func WriteMsg(w io.Writer, m *Msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = w.Write(buf)
	return err
}

// ReadMsg reads a length prefixed JSON message.
func ReadMsg(r io.Reader) (*Msg, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > 1<<20 {
		return nil, errors.New("control message too large")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var m Msg
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// PairProof proves knowledge of the PIN shown on the host, bound to both
// keys so a proof cannot be replayed for another client or host. The QUIC
// channel is already authenticated and encrypted, so the PIN only has to
// resist online guessing (the host allows few attempts per PIN).
func PairProof(pin string, client, host key.Public) string {
	m := hmac.New(sha256.New, []byte(pin))
	m.Write([]byte("remote-pair-v1"))
	m.Write(client[:])
	m.Write(host[:])
	return hex.EncodeToString(m.Sum(nil))
}
