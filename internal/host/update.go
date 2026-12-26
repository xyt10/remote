package host

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/stream"
)

// update has the program replace itself, once at a time. The new one starts
// a moment later, so whoever asked still gets the answer.
func (h *Host) update(ctx context.Context, from string, program io.Reader, say func(done, total int64)) (string, error) {
	if h.cfg.Update == nil {
		return "", errors.New("this host cannot update itself")
	}
	if !h.updating.TryLock() {
		return "", errors.New("already updating")
	}
	h.cfg.Logf("host: %s asked for an update", from)
	v, err := h.cfg.Update(ctx, program, say)
	if err != nil {
		h.updating.Unlock()
		h.cfg.Logf("host: update: %v", err)
		return "", err
	}
	h.cfg.Logf("host: updated from %s to %s, starting it", h.cfg.Version, v)
	time.AfterFunc(time.Second, h.cfg.Updated) // and stays locked
	return v, nil
}

func (h *Host) serveUpdate(ctx context.Context, s *quic.Stream, from string, paired bool, action string) {
	res := &stream.Msg{Type: stream.MsgUpdateStatus, Build: h.cfg.Version}
	var err error
	switch {
	case !paired:
		err = errors.New("not paired: connect to this host once to pair")
	case action == "":
	case h.cfg.NoInput:
		err = errors.New("not allowed")
	default:
		// It goes on if the client leaves.
		var v string
		v, err = h.update(ctx, from, nil, func(done, total int64) {
			s.SetWriteDeadline(time.Now().Add(5 * time.Second))
			stream.WriteMsg(s, &stream.Msg{Type: stream.MsgUpdateStatus, Done: done, Size: total})
		})
		if err == nil {
			res.Build = v
		}
	}
	if res.OK = err == nil; err != nil {
		res.Error = err.Error()
		if !paired {
			res.Build = ""
		}
	}
	s.SetWriteDeadline(time.Now().Add(5 * time.Second))
	stream.WriteMsg(s, res)
}
