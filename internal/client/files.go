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

// List reads a directory of a host: name inside path; both empty: where the
// host starts. The answer has Path, Parent and Entries.
func (c *Client) List(ctx context.Context, host, path, name string) (*stream.Msg, error) {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgFileList, Path: path, Text: name})
	if err != nil {
		return nil, err
	}
	defer qc.CloseWithError(0, "")
	s.Close()
	return result(s)
}

// Get reads a file of a host. open is told its name and size, and gives what
// to write it to.
func (c *Client) Get(ctx context.Context, host, path, name string, open func(name string, size int64) (io.Writer, error)) error {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgFileGet, Path: path, Text: name})
	if err != nil {
		return err
	}
	defer qc.CloseWithError(0, "")
	stop := context.AfterFunc(ctx, func() { s.CancelRead(1) })
	defer stop()
	s.Close()
	res, err := result(s)
	if err != nil {
		return err
	}
	w, err := open(res.Path, res.Size)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(w, s, res.Size); err != nil {
		return errors.New("download interrupted: " + err.Error())
	}
	return nil
}

// Put writes a file to a directory of a host ("": where it keeps uploads)
// and returns where it is.
func (c *Client) Put(ctx context.Context, host, path, name string, size int64, r io.Reader) (*stream.Msg, error) {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgFilePut, Path: path, Text: name, Size: size})
	if err != nil {
		return nil, err
	}
	defer qc.CloseWithError(0, "")
	stop := context.AfterFunc(ctx, func() { s.CancelWrite(1); s.CancelRead(1) })
	defer stop()
	// If the host refuses, it answers at once and stops reading.
	early := make(chan struct{})
	var res *stream.Msg
	var rerr error
	go func() { res, rerr = result(s); close(early) }()
	if _, err := io.CopyN(s, r, size); err != nil {
		s.CancelWrite(1)
		<-early
		if rerr == nil {
			rerr = errors.New("upload interrupted: " + err.Error())
		}
		return nil, rerr
	}
	s.Close()
	<-early
	return res, rerr
}

func (c *Client) handleFileList(w http.ResponseWriter, r *http.Request) {
	if !c.allowed(w, r) {
		return
	}
	q := r.URL.Query()
	res, err := c.List(r.Context(), q.Get("host"), q.Get("path"), q.Get("name"))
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
	q, started := r.URL.Query(), false
	err := c.Get(r.Context(), q.Get("host"), q.Get("path"), q.Get("name"), func(name string, size int64) (io.Writer, error) {
		started = true
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		return w, nil
	})
	if err != nil && !started { // a short copy shows up as a failed download
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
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
	res, err := c.Put(r.Context(), q.Get("host"), q.Get("path"), q.Get("name"), r.ContentLength, r.Body)
	if err != nil {
		jsonError(w, err)
		return
	}
	jsonReply(w, http.StatusOK, map[string]any{"ok": true, "path": res.Path, "size": res.Size})
}
