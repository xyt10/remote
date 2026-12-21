package host

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

// jpegSplitter cuts a stream of concatenated JPEG images (ffmpeg's mjpeg
// output) into single images by walking the JPEG markers, so a frame can be
// sent as soon as its end-of-image marker arrives.
type jpegSplitter struct {
	r *bufio.Reader
}

const maxJPEGFrame = 32 << 20

func newJPEGSplitter(r io.Reader) *jpegSplitter {
	return &jpegSplitter{r: bufio.NewReaderSize(r, 1<<20)}
}

// marker reads the next marker byte, skipping 0xFF fill bytes.
func (j *jpegSplitter) marker() (byte, error) {
	b, err := j.r.ReadByte()
	if err != nil {
		return 0, err
	}
	if b != 0xFF {
		return 0, errors.New("lost JPEG sync")
	}
	for b == 0xFF {
		if b, err = j.r.ReadByte(); err != nil {
			return 0, err
		}
	}
	return b, nil
}

// Next returns the next complete JPEG image.
func (j *jpegSplitter) Next() ([]byte, error) {
	// Find the start of image (FF D8).
	prev := byte(0)
	for {
		b, err := j.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if prev == 0xFF && b == 0xD8 {
			break
		}
		prev = b
	}
	out := []byte{0xFF, 0xD8}
	m, err := j.marker()
	for {
		if err != nil {
			return nil, err
		}
		if len(out) > maxJPEGFrame {
			return nil, errors.New("JPEG frame too large")
		}
		out = append(out, 0xFF, m)
		switch {
		case m == 0xD9: // end of image
			return out, nil
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7): // markers without a length
			m, err = j.marker()
			continue
		}
		var l [2]byte
		if _, err := io.ReadFull(j.r, l[:]); err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(l[:]))
		if n < 2 {
			return nil, errors.New("bad JPEG segment length")
		}
		out = append(out, l[:]...)
		start := len(out)
		out = append(out, make([]byte, n-2)...)
		if _, err := io.ReadFull(j.r, out[start:]); err != nil {
			return nil, err
		}
		if m != 0xDA {
			m, err = j.marker()
			continue
		}
		// Start of scan: entropy coded data follows, in which 0xFF is
		// always followed by 0x00 (stuffing) or a restart marker. Anything
		// else is the next real marker.
		m, err = j.scan(&out)
	}
}

func (j *jpegSplitter) scan(out *[]byte) (byte, error) {
	for {
		b, err := j.r.ReadByte()
		if err != nil {
			return 0, err
		}
		if b != 0xFF {
			*out = append(*out, b)
			if len(*out) > maxJPEGFrame {
				return 0, errors.New("JPEG frame too large")
			}
			continue
		}
		c, err := j.r.ReadByte()
		for err == nil && c == 0xFF {
			c, err = j.r.ReadByte()
		}
		if err != nil {
			return 0, err
		}
		if c == 0x00 || (c >= 0xD0 && c <= 0xD7) {
			*out = append(*out, 0xFF, c)
			continue
		}
		return c, nil
	}
}
