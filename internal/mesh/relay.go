package mesh

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/key"
)

// relayClient keeps a connection to the coordinator's relay and forwards
// packets for peers we cannot reach directly.
type relayClient struct {
	url    *url.URL
	priv   key.Private
	logf   func(string, ...any)
	onRecv func(from key.Public, b []byte)
	sendCh chan []byte
}

func newRelayClient(controlURL string, priv key.Private, logf func(string, ...any), onRecv func(key.Public, []byte)) (*relayClient, error) {
	u, err := url.Parse(controlURL)
	if err != nil {
		return nil, err
	}
	return &relayClient{url: u, priv: priv, logf: logf, onRecv: onRecv, sendCh: make(chan []byte, 1024)}, nil
}

// Send queues b for dst. It never blocks; packets are dropped when the queue
// is full, exactly as a congested UDP path would.
func (r *relayClient) Send(dst key.Public, b []byte) {
	f := make([]byte, 0, 4+1+32+len(b))
	f = append(f, 0, 0, 0, 0, coord.FrameSend)
	f = append(f, dst[:]...)
	f = append(f, b...)
	n := uint32(len(f) - 4)
	f[0], f[1], f[2], f[3] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
	select {
	case r.sendCh <- f:
	default:
	}
}

// run stays connected until ctx ends. live is for one connection: it ends
// when the computer has slept, as the connection is most likely dead then.
func (r *relayClient) run(ctx context.Context, live func() context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		lctx := live()
		err := r.session(lctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute || lctx.Err() != nil {
			backoff = time.Second
		}
		r.logf("relay: disconnected: %v (retry in %v)", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (r *relayClient) dial(ctx context.Context) (net.Conn, error) {
	host := r.url.Host
	if r.url.Port() == "" {
		if r.url.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}
	if r.url.Scheme == "https" {
		return (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: r.url.Hostname()}}).DialContext(ctx, "tcp", host)
	}
	return d.DialContext(ctx, "tcp", host)
}

func (r *relayClient) session(ctx context.Context) error {
	c, err := r.dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	c.SetDeadline(time.Now().Add(15 * time.Second))
	path := strings.TrimRight(r.url.EscapedPath(), "/") + "/relay"
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: %s\r\nConnection: Upgrade\r\n\r\n", path, r.url.Host, coord.RelayUpgrade)
	br := bufio.NewReaderSize(c, 64<<10)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return fmt.Errorf("relay upgrade: %s", resp.Status)
	}
	nonce := make([]byte, 32)
	if _, err := io.ReadFull(br, nonce); err != nil {
		return err
	}
	pub := r.priv.Public()
	auth := append(pub[:], r.priv.Sign(coord.RelayAuthMessage(nonce))...)
	if _, err := c.Write(auth); err != nil {
		return err
	}
	var ok [1]byte
	if _, err := io.ReadFull(br, ok[:]); err != nil {
		return err
	}
	if ok[0] != 1 {
		return fmt.Errorf("relay rejected us (not registered?)")
	}
	c.SetDeadline(time.Time{})
	r.logf("relay: connected to %s", r.url.Host)

	errc := make(chan error, 2)
	done := make(chan struct{})
	defer close(done)
	go func() {
		bw := bufio.NewWriterSize(c, 64<<10)
		ka := time.NewTicker(20 * time.Second)
		defer ka.Stop()
		for {
			select {
			case <-done:
				return
			case f := <-r.sendCh:
				bw.Write(f)
				for n := len(r.sendCh); n > 0; n-- {
					bw.Write(<-r.sendCh)
				}
			case <-ka.C:
				coord.WriteFrame(bw, coord.FrameKeepAlive, key.Public{}, nil)
			}
			c.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if err := bw.Flush(); err != nil {
				errc <- err
				return
			}
		}
	}()
	go func() {
		for {
			c.SetReadDeadline(time.Now().Add(60 * time.Second))
			typ, from, payload, err := coord.ReadFrame(br)
			if err != nil {
				errc <- err
				return
			}
			if typ == coord.FrameRecv {
				r.onRecv(from, payload)
			}
		}
	}()
	return <-errc
}
