//go:build !darwin

package client

import "errors"

// Everywhere else the page can decode Opus itself.
type opusDecoder struct{}

func newOpusDecoder() (*opusDecoder, error)        { return nil, errors.New("the page has to decode it") }
func (*opusDecoder) decode([]byte) ([]byte, error) { return nil, nil }
func (*opusDecoder) close()                        {}
