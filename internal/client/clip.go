package client

import (
	"context"
	"errors"
	"io"

	"github.com/xyt10/remote/internal/clip"
	"github.com/xyt10/remote/internal/stream"
)

// GetClip fetches what a ClipNews told of. Files go to a folder of their own
// in base. say is told how much has come.
func (c *Client) GetClip(ctx context.Context, host string, n *ClipNews, base string, say func(int)) (clip.Content, error) {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgClipGet, Kind: n.Kind, T: n.ID})
	if err != nil {
		return clip.Content{}, err
	}
	defer qc.CloseWithError(0, "")
	stop := context.AfterFunc(ctx, func() { s.CancelRead(1) })
	defer stop()
	s.Close()
	res, err := result(s)
	if err != nil {
		return clip.Content{}, err
	}
	// Not more than what was announced, which somebody agreed to.
	left := n.Size
	for _, e := range res.Entries {
		if left -= e.Size; e.Size < 0 || left < 0 {
			return clip.Content{}, errors.New("the host sends more than it said")
		}
	}
	return clip.Receive(io.TeeReader(s, counter(say)), res.Kind, res.Entries, base)
}

// PutClip puts a picture or files on the host's clipboard.
func (c *Client) PutClip(ctx context.Context, host string, set *clip.Set, say func(int)) error {
	qc, s, err := c.fileOp(ctx, host, &stream.Msg{Type: stream.MsgClipPut, Kind: set.Kind, Entries: set.Entries, Size: set.Size, Count: set.Count})
	if err != nil {
		return err
	}
	defer qc.CloseWithError(0, "")
	stop := context.AfterFunc(ctx, func() { s.CancelWrite(1); s.CancelRead(1) })
	defer stop()
	// If the host refuses, it answers at once and stops reading.
	early := make(chan error, 1)
	go func() { _, err := result(s); early <- err }()
	if err := set.Send(io.MultiWriter(s, counter(say))); err != nil {
		s.CancelWrite(1)
		if rerr := <-early; rerr != nil && ctx.Err() == nil {
			return errors.Join(rerr, err)
		}
		return err
	}
	s.Close()
	return <-early
}

type counter func(int)

func (c counter) Write(b []byte) (int, error) {
	if c != nil {
		c(len(b))
	}
	return len(b), nil
}
