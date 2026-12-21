package host

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// flvReader extracts H.264 access units from an FLV byte stream. We ask
// ffmpeg for FLV instead of a raw Annex B stream because FLV frames every
// encoded picture with a length, so a frame can be sent the moment ffmpeg
// writes it (raw H.264 only reveals a frame's end when the next one starts,
// which would add a frame of latency).
type flvReader struct {
	r       *bufio.Reader
	sps     [][]byte
	pps     [][]byte
	lenSize int
}

type avFrame struct {
	key  bool
	pts  int64 // ms
	data []byte
}

var startCode = []byte{0, 0, 0, 1}

func newFLVReader(r io.Reader) (*flvReader, error) {
	f := &flvReader{r: bufio.NewReaderSize(r, 1<<20), lenSize: 4}
	hdr := make([]byte, 13)
	if _, err := io.ReadFull(f.r, hdr); err != nil {
		return nil, err
	}
	if string(hdr[:3]) != "FLV" {
		return nil, errors.New("not an FLV stream")
	}
	if skip := int(binary.BigEndian.Uint32(hdr[5:9])) - 9; skip > 0 {
		f.r.Discard(skip)
	}
	return f, nil
}

// Next returns the next video frame in Annex B format. Keyframes carry the
// SPS/PPS in front so a decoder can start from any keyframe.
func (f *flvReader) Next() (*avFrame, error) {
	for {
		var th [11]byte
		if _, err := io.ReadFull(f.r, th[:]); err != nil {
			return nil, err
		}
		typ := th[0]
		size := int(th[1])<<16 | int(th[2])<<8 | int(th[3])
		ts := int64(th[4])<<16 | int64(th[5])<<8 | int64(th[6]) | int64(th[7])<<24
		body := make([]byte, size)
		if _, err := io.ReadFull(f.r, body); err != nil {
			return nil, err
		}
		if _, err := f.r.Discard(4); err != nil { // previous tag size
			return nil, err
		}
		if typ != 9 || size < 5 {
			continue
		}
		frameType, codec := body[0]>>4, body[0]&0x0f
		if codec != 7 {
			return nil, fmt.Errorf("unsupported FLV video codec %d (only H.264)", codec)
		}
		switch body[1] {
		case 0: // AVCDecoderConfigurationRecord
			if err := f.parseConfig(body[5:]); err != nil {
				return nil, err
			}
		case 1:
			out := make([]byte, 0, len(body)+256)
			key := frameType == 1
			if key {
				for _, s := range f.sps {
					out = append(append(out, startCode...), s...)
				}
				for _, p := range f.pps {
					out = append(append(out, startCode...), p...)
				}
			}
			b := body[5:]
			for len(b) >= f.lenSize {
				var n int
				for i := 0; i < f.lenSize; i++ {
					n = n<<8 | int(b[i])
				}
				b = b[f.lenSize:]
				if n > len(b) {
					return nil, errors.New("bad NAL length")
				}
				out = append(append(out, startCode...), b[:n]...)
				b = b[n:]
			}
			return &avFrame{key: key, pts: ts, data: out}, nil
		}
	}
}

func (f *flvReader) parseConfig(b []byte) error {
	if len(b) < 7 {
		return errors.New("short avcC")
	}
	f.lenSize = int(b[4]&3) + 1
	f.sps, f.pps = nil, nil
	n := int(b[5] & 0x1f)
	b = b[6:]
	read := func() ([]byte, error) {
		if len(b) < 2 {
			return nil, errors.New("short avcC")
		}
		l := int(binary.BigEndian.Uint16(b))
		if len(b) < 2+l {
			return nil, errors.New("short avcC")
		}
		v := append([]byte(nil), b[2:2+l]...)
		b = b[2+l:]
		return v, nil
	}
	for i := 0; i < n; i++ {
		s, err := read()
		if err != nil {
			return err
		}
		f.sps = append(f.sps, s)
	}
	if len(b) < 1 {
		return errors.New("short avcC")
	}
	n = int(b[0])
	b = b[1:]
	for i := 0; i < n; i++ {
		p, err := read()
		if err != nil {
			return err
		}
		f.pps = append(f.pps, p)
	}
	return nil
}

// oggReader extracts packets from an Ogg stream (used for Opus audio).
type oggReader struct {
	r       *bufio.Reader
	partial []byte
	queue   [][]byte
}

func newOggReader(r io.Reader) *oggReader {
	return &oggReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// Next returns the next complete packet.
func (o *oggReader) Next() ([]byte, error) {
	for len(o.queue) == 0 {
		var h [27]byte
		if _, err := io.ReadFull(o.r, h[:]); err != nil {
			return nil, err
		}
		if string(h[:4]) != "OggS" {
			return nil, errors.New("lost Ogg sync")
		}
		segs := make([]byte, h[26])
		if _, err := io.ReadFull(o.r, segs); err != nil {
			return nil, err
		}
		total := 0
		for _, s := range segs {
			total += int(s)
		}
		data := make([]byte, total)
		if _, err := io.ReadFull(o.r, data); err != nil {
			return nil, err
		}
		if h[5]&1 == 0 { // not a continuation: drop stale partial data
			o.partial = nil
		}
		off := 0
		for _, s := range segs {
			o.partial = append(o.partial, data[off:off+int(s)]...)
			off += int(s)
			if s < 255 {
				o.queue = append(o.queue, o.partial)
				o.partial = nil
			}
		}
	}
	p := o.queue[0]
	o.queue = o.queue[1:]
	return p, nil
}
