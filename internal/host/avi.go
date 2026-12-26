package host

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"

	"github.com/xyt10/remote/internal/decode"
)

// aviReader extracts HEVC and AV1 pictures from an AVI byte stream. AVI puts
// a length in front of every picture, too, and unlike with FLV every ffmpeg
// agrees on how these two go into it.
type aviReader struct {
	r     *bufio.Reader
	codec string
	sets  []byte // parameter sets for encoders that send them only here
}

func newAVIReader(r io.Reader, codec string) (*aviReader, error) {
	a := &aviReader{r: bufio.NewReaderSize(r, 1<<20), codec: codec}
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(a.r, hdr); err != nil {
		return nil, err
	}
	if string(hdr[:4]) != "RIFF" || string(hdr[8:]) != "AVI " {
		return nil, errors.New("not an AVI stream")
	}
	return a, nil
}

// Next returns the next picture. Keyframes carry the parameter sets.
func (a *aviReader) Next() (*avFrame, error) {
	for {
		var h [8]byte
		if _, err := io.ReadFull(a.r, h[:]); err != nil {
			return nil, err
		}
		id, size := string(h[:4]), int(binary.LittleEndian.Uint32(h[4:]))
		switch id {
		case "RIFF", "LIST": // what is in it comes next
			if _, err := a.r.Discard(4); err != nil {
				return nil, err
			}
			continue
		case "strf", "00dc", "00db":
		default:
			if _, err := io.CopyN(io.Discard, a.r, int64(size+size&1)); err != nil {
				return nil, err
			}
			continue
		}
		if size > 64<<20 {
			return nil, errors.New("bad AVI chunk")
		}
		b := make([]byte, size)
		if _, err := io.ReadFull(a.r, b); err != nil {
			return nil, err
		}
		if size&1 == 1 {
			// The filling comes with the next write, maybe.
			if _, err := a.r.Discard(1); err != nil {
				return nil, err
			}
		}
		if id == "strf" {
			if len(b) > 40 {
				a.sets = decode.ParameterSets(a.codec, b[40:])
			}
			continue
		}
		if len(b) == 0 {
			continue // a gap in time
		}
		key, complete := decode.Keyframe(a.codec, b)
		if key && !complete {
			b = append(append([]byte(nil), a.sets...), b...)
		}
		if a.codec == "av1" && b[0] != av1Delimiter[0] {
			b = append(append([]byte(nil), av1Delimiter...), b...)
		}
		return &avFrame{key: key, data: b}, nil
	}
}

var av1Delimiter = []byte{0x12, 0}
