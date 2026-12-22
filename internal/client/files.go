package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/stream"
)

// File transfer endpoints of the local UI. Unlike the WebSocket they are
// plain HTTP requests, which any web page can send to 127.0.0.1, so each one
// must carry a token that only our own page can read (from /api/peers).

func newToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *Client) allowed(w http.ResponseWriter, r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "cross-site request rejected", http.StatusForbidden)
		return false
	}
	tok := r.Header.Get("X-Remote-Token")
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	if tok != c.token {
		http.Error(w, "missing or wrong token", http.StatusForbidden)
		return false
	}
	return true
}

// fileOp connects to a host and sends the first message of a file
// operation. The caller closes the connection when done.
func (c *Client) fileOp(ctx context.Context, hostName string, m *stream.Msg) (*quic.Conn, *quic.Stream, error) {
	peer, ok := c.node.FindPeer(hostName)
	if !ok {
		return nil, nil, errors.New("unknown host " + hostName)
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	qc, err := c.node.Dial(dctx, peer.Key, stream.ALPN)
	if err != nil {
		return nil, nil, errors.New("cannot reach host: " + err.Error())
	}
	s, err := qc.OpenStreamSync(dctx)
	if err == nil {
		err = stream.WriteMsg(s, m)
	}
	if err != nil {
		qc.CloseWithError(0, "")
		return nil, nil, err
	}
	return qc, s, nil
}

// result reads the host's answer; a refusal becomes an error.
func result(s *quic.Stream) (*stream.Msg, error) {
	res, err := stream.ReadMsg(s)
	if err != nil {
		return nil, errors.New("host closed the transfer: " + err.Error())
	}
	if res.Type != stream.MsgFileResult || !res.OK {
		if res.Error == "" {
			res.Error = "refused by host"
		}
		return nil, errors.New(res.Error)
	}
	return res, nil
}

func jsonReply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, err error) {
	jsonReply(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
}

func (c *Client) handleFileList(w http.ResponseWriter, r *http.Request) {
	if !c.allowed(w, r) {
		return
	}
	q := r.URL.Query()
	qc, s, err := c.fileOp(r.Context(), q.Get("host"), &stream.Msg{Type: stream.MsgFileList, Path: q.Get("path"), Text: q.Get("name")})
	if err != nil {
		jsonError(w, err)
		return
	}
	defer qc.CloseWithError(0, "")
	s.Close()
	res, err := result(s)
	if err != nil {
		jsonError(w, err)
		return
	}
	if res.Entries == nil {
		res.Entries = []stream.FileEntry{}
	}
	jsonReply(w, http.StatusOK, map[string]any{"path": res.Path, "parent": res.Parent, "entries": res.Entries})
}

func (c *Client) handleFileGet(w http.ResponseWriter, r *http.Request) {
	if !c.allowed(w, r) {
		return
	}
	q := r.URL.Query()
	qc, s, err := c.fileOp(r.Context(), q.Get("host"), &stream.Msg{Type: stream.MsgFileGet, Path: q.Get("path"), Text: q.Get("name")})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer qc.CloseWithError(0, "")
	s.Close()
	res, err := result(s)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(res.Path))
	w.Header().Set("Content-Length", strconv.FormatInt(res.Size, 10))
	io.CopyN(w, s, res.Size) // a short copy shows up as a failed download
}

func (c *Client) handleFilePut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !c.allowed(w, r) {
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "Content-Length required", http.StatusLengthRequired)
		return
	}
	q := r.URL.Query()
	qc, s, err := c.fileOp(r.Context(), q.Get("host"), &stream.Msg{Type: stream.MsgFilePut, Path: q.Get("path"), Text: q.Get("name"), Size: r.ContentLength})
	if err != nil {
		jsonError(w, err)
		return
	}
	defer qc.CloseWithError(0, "")
	// If the host refuses, it answers at once and stops reading.
	early := make(chan struct{})
	var res *stream.Msg
	var rerr error
	go func() { res, rerr = result(s); close(early) }()
	if _, err := io.CopyN(s, r.Body, r.ContentLength); err != nil {
		s.CancelWrite(1)
		<-early
		if rerr == nil {
			rerr = errors.New("upload interrupted: " + err.Error())
		}
		jsonError(w, rerr)
		return
	}
	s.Close()
	<-early
	if rerr != nil {
		jsonError(w, rerr)
		return
	}
	jsonReply(w, http.StatusOK, map[string]any{"ok": true, "path": res.Path, "size": res.Size})
}
