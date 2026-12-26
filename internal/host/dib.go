package host

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"math/bits"
)

// Pictures on the Windows clipboard are "device independent bitmaps": a BMP
// file without its first 14 bytes.

const (
	biRGB       = 0
	biBitfields = 3
	dibHeader   = 40
)

var errDIB = errors.New("unknown kind of picture on the clipboard")

func dibToPNG(b []byte) ([]byte, error) {
	if len(b) < dibHeader {
		return nil, errDIB
	}
	u32 := func(at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }
	hdr, w, h := int64(u32(0)), int64(int32(u32(4))), int64(int32(u32(8)))
	depth, comp, used := int(binary.LittleEndian.Uint16(b[14:])), u32(16), int64(u32(32))
	down := h < 0
	if down {
		h = -h
	}
	if hdr < dibHeader || hdr > int64(len(b)) || w <= 0 || h <= 0 || w > 1<<15 || h > 1<<15 {
		return nil, errDIB
	}
	at := hdr
	var mask [4]uint32
	var palette []byte
	switch {
	case comp == biBitfields && (depth == 16 || depth == 32):
		// In newer headers the masks are a part of the header.
		if hdr == dibHeader {
			at += 12
		}
		if int64(len(b)) < dibHeader+12 {
			return nil, errDIB
		}
		mask = [4]uint32{u32(40), u32(44), u32(48)}
		if hdr >= 56 {
			mask[3] = u32(52)
		}
		at += used * 4
	case comp != biRGB:
		return nil, errDIB
	case depth == 32:
		mask = [4]uint32{0xFF0000, 0xFF00, 0xFF, 0xFF000000}
		at += used * 4
	case depth == 16:
		mask = [4]uint32{0x7C00, 0x3E0, 0x1F}
		at += used * 4
	case depth == 24:
		at += used * 4
	case depth == 1 || depth == 4 || depth == 8:
		if used == 0 || used > 1<<depth {
			used = 1 << depth
		}
		if at+used*4 > int64(len(b)) {
			return nil, errDIB
		}
		palette = b[at : at+used*4]
		at += used * 4
	default:
		return nil, errDIB
	}
	row := (w*int64(depth) + 31) / 32 * 4
	if at < 0 || at+row*h > int64(len(b)) {
		return nil, errDIB
	}
	pick := func(p, m uint32) uint8 {
		if m == 0 {
			return 0
		}
		v := uint64(p&m) >> bits.TrailingZeros32(m)
		return uint8(v * 255 / (uint64(m) >> bits.TrailingZeros32(m)))
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	seen := false // some alpha; most programs leave it 0 and mean opaque
	for y := range int(h) {
		src := b[at+int64(y)*row:]
		to := y
		if !down {
			to = int(h) - 1 - y
		}
		dst := img.Pix[to*img.Stride:]
		for x := range int(w) {
			d := dst[x*4 : x*4+4 : x*4+4]
			switch depth {
			case 32, 16:
				var p uint32
				if depth == 32 {
					p = binary.LittleEndian.Uint32(src[x*4:])
				} else {
					p = uint32(binary.LittleEndian.Uint16(src[x*2:]))
				}
				if depth == 32 && mask[0] == 0xFF0000 && mask[1] == 0xFF00 && mask[2] == 0xFF {
					d[0], d[1], d[2] = uint8(p>>16), uint8(p>>8), uint8(p)
				} else {
					d[0], d[1], d[2] = pick(p, mask[0]), pick(p, mask[1]), pick(p, mask[2])
				}
				d[3] = pick(p, mask[3])
				seen = seen || d[3] != 0
			case 24:
				d[0], d[1], d[2] = src[x*3+2], src[x*3+1], src[x*3]
			default:
				i := int(src[x*depth/8]) >> (8 - depth - x*depth%8) & (1<<depth - 1)
				if i*4+2 < len(palette) {
					d[0], d[1], d[2] = palette[i*4+2], palette[i*4+1], palette[i*4]
				}
			}
		}
	}
	if !seen {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return toPNG(img)
}

func toPNG(img image.Image) ([]byte, error) {
	var out bytes.Buffer
	err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&out, img)
	return out.Bytes(), err
}

// pngToDIB is for the programs that know no PNG on the clipboard. They know
// no transparency either: that becomes white.
func pngToDIB(b []byte) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	r := src.Bounds()
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(img, img.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(img, img.Rect, src, r.Min, draw.Over)
	w, h := r.Dx(), r.Dy()
	out := make([]byte, dibHeader+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(out, dibHeader)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(w*h*4))
	for y := range h {
		s, d := img.Pix[(h-1-y)*img.Stride:], out[dibHeader+y*w*4:]
		for x := range w {
			d[x*4], d[x*4+1], d[x*4+2], d[x*4+3] = s[x*4+2], s[x*4+1], s[x*4], 255
		}
	}
	return out, nil
}
