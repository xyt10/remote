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
	"crypto/pbkdf2"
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
	Name     string    `json:"name,omitempty"`
	Version  int       `json:"version,omitempty"`
	Paired   bool      `json:"paired,omitempty"`
	Screen   *Size     `json:"screen,omitempty"`
	Codecs   []string  `json:"codecs,omitempty"`
	Displays []Display `json:"displays,omitempty"`
	Features []string  `json:"features,omitempty"` // FeatureClipboard, ...

	// update_status; hello: the program's version, e.g. 0.3.0
	Build string `json:"build,omitempty"`
	Done  int64  `json:"done,omitempty"` // bytes, of Size

	// pair_pin / pair_result
	Proof    string `json:"proof,omitempty"`
	Password bool   `json:"password,omitempty"` // the proof is of the host's password, not of a PIN
	OK       bool   `json:"ok,omitempty"`
	Error    string `json:"error,omitempty"`

	// start / started
	Video   *VideoParams `json:"video,omitempty"`
	Audio   bool         `json:"audio,omitempty"`
	Display int          `json:"display,omitempty"`  // index into hello's Displays
	LockEnd bool         `json:"lock_end,omitempty"` // lock the screen when the client leaves

	// clipboard; notice: details
	Text string `json:"text,omitempty"`

	// clipboard with a picture or files, clip_get, clip_put: ClipImage or
	// ClipFiles. T names the content, Size and Count say how much it is.
	Kind  string `json:"kind,omitempty"`
	Count int    `json:"count,omitempty"`

	// action / notice
	Action string `json:"action,omitempty"`

	// file_list / file_get / file_put / file_result
	Path    string      `json:"path,omitempty"`
	Parent  string      `json:"parent,omitempty"` // file_result of file_list: "" at the top
	Size    int64       `json:"size,omitempty"`
	Entries []FileEntry `json:"entries,omitempty"`

	// ping / pong (client clock, echoed back)
	T int64 `json:"t,omitempty"`
}

// Size is a pixel size.
type Size struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Display is one monitor of the host: its position in the host's desktop
// layout and its size in pixels (what capture delivers).
type Display struct {
	Name    string `json:"name"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	W       int    `json:"w"`
	H       int    `json:"h"`
	Primary bool   `json:"primary,omitempty"`
}

// FileEntry is one item of a host directory listing.
type FileEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir,omitempty"`
	Size  int64  `json:"size,omitempty"`
	MTime int64  `json:"mtime,omitempty"` // unix seconds
}

// Optional host features, announced in hello.
const (
	FeatureClipboard = "clipboard"
	FeatureFiles     = "files"
	FeatureLock      = "lock"
	FeatureText      = "text"     // InputText events are typed on the host
	FeatureSecure    = "secure"   // lock screen and administrator prompts can be seen and used
	FeatureSAS       = "sas"      // ActionSAS works
	FeaturePower     = "power"    // ActionSleep, ActionRestart and ActionShutdown work
	FeaturePrivacy   = "privacy"  // ActionPrivacyOn and ActionPrivacyOff work
	FeaturePassword  = "password" // pairs with a password, too
	FeatureClipData  = "clipdata" // clip_get and clip_put; also announced by clients
)

// VideoParams are the stream settings the client asks for.
type VideoParams struct {
	Codec       string `json:"codec"` // "h264", "hevc", "av1" or "jpeg"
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
	MsgClipboard  = "clipboard" // both ways: clipboard text changed
	MsgAction     = "action"    // client: Action (ActionLock, ...)
	MsgNotice     = "notice"    // host: Action says why the picture stands still, "" = it moves again

	// File transfer runs on its own QUIC stream: the client opens it and
	// sends one of these first, naming a directory (Path, "" = home or the
	// uploads folder) and an entry in it (Text). file_put is followed by
	// Size bytes of file data; file_get is answered with a file_result
	// carrying Size, then the data; file_list with a file_result carrying
	// Path, Parent and Entries.
	MsgFileList   = "file_list"
	MsgFileGet    = "file_get"
	MsgFilePut    = "file_put"
	MsgFileResult = "file_result"

	// Pictures and files of the clipboard, on their own streams as well. The
	// host tells of them with a clipboard message, and the client asks for the
	// content (T) with clip_get; the answer is a file_result with Kind and
	// Entries and then the data of all entries. clip_put has Kind and Entries
	// itself, followed by the data; the host puts it on its clipboard and
	// answers with file_result.
	MsgClipGet = "clip_get"
	MsgClipPut = "clip_put"

	// The first message of a connection, too: asks for the host's version
	// (Action "") or that it replaces itself by the newest release
	// (ActionUpdate). The host answers with update_status: Done and Size while
	// it works, at last OK and Build or Error.
	MsgUpdate       = "update"
	MsgUpdateStatus = "update_status"
)

// ActionUpdate is for MsgUpdate.
const ActionUpdate = "install"

// What else than text a clipboard can hold.
const (
	ClipImage = "image"
	ClipFiles = "files"
)

// MaxClipboard is the largest clipboard text synced, in bytes.
const MaxClipboard = 512 << 10

// ErrTakenOver ends a session because another client started one.
const ErrTakenOver = "another client started streaming"

// Actions.
const (
	ActionLock = "lock" // lock the host's screen
	ActionSAS  = "sas"  // press Ctrl+Alt+Del on a Windows host

	ActionSleep    = "sleep"
	ActionRestart  = "restart"
	ActionShutdown = "shutdown"

	// The host's own screen goes black and its mouse and keyboard dead,
	// until it is switched off again or the client leaves.
	ActionPrivacyOn  = "privacy_on"
	ActionPrivacyOff = "privacy_off"
)

// NoticeFailed says that an action did not work; Text says why.
const NoticeFailed = "action_failed"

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

// PasswordProof proves knowledge of the password of a host. PasswordKey is
// slow on purpose, and what the host keeps instead of the password.
func PasswordProof(passwordKey string, client, host key.Public) string {
	return PairProof("password "+passwordKey, client, host)
}

// PasswordKey derives a key from a host's password.
func PasswordKey(password string, host key.Public) string {
	k, err := pbkdf2.Key(sha256.New, password, append([]byte("remote-password-v1"), host[:]...), 200_000, 32)
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(k)
}
