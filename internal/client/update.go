package client

import (
	"context"
	"errors"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/xyt10/remote/internal/stream"
)

// ErrOldHost means that the host is from before hosts could update
// themselves.
var ErrOldHost = errors.New("the host is too old to update itself")

// HostVersion asks a host for the version of its program.
func (c *Client) HostVersion(ctx context.Context, host string) (string, error) {
	return c.updateOp(ctx, host, "", nil)
}

// UpdateHost has a host replace itself by the newest release and returns
// the version. It is away for some seconds afterwards.
func (c *Client) UpdateHost(ctx context.Context, host string, say func(done, total int64)) (string, error) {
	return c.updateOp(ctx, host, stream.ActionUpdate, say)
}

func (c *Client) updateOp(ctx context.Context, host, action string, say func(done, total int64)) (string, error) {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgUpdate, Action: action})
	if err != nil {
		return "", err
	}
	defer qc.CloseWithError(0, "")
	stop := context.AfterFunc(ctx, func() { s.CancelRead(1) })
	defer stop()
	s.Close()
	for {
		wait := 15 * time.Second
		if action != "" {
			wait = 5 * time.Minute // checking and unpacking say nothing
		}
		s.SetReadDeadline(time.Now().Add(wait))
		m, err := stream.ReadMsg(s)
		var bye *quic.ApplicationError
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case errors.As(err, &bye) && bye.Remote && bye.ErrorCode == 0:
			return "", ErrOldHost // it knows no such question
		case err != nil:
			return "", errors.New("connection to host lost: " + err.Error())
		case m.Type != stream.MsgUpdateStatus:
			return "", ErrOldHost
		case m.Error != "":
			return "", errors.New(m.Error)
		case m.OK:
			return m.Build, nil
		case say != nil:
			say(m.Done, m.Size)
		}
	}
}
