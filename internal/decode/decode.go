// Package decode turns encoded pictures into pixels, with the decoder that
// the system brings along (Media Foundation on Windows, VideoToolbox on the
// Mac), which uses the graphics card where it can, or else with ffmpeg.
package decode

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"sync"
)

// Picture is a decoded picture in NV12: H rows of brightness, Stride bytes
// each, then H/2 rows of colour in pairs. Stride is a multiple of 4 and H is
// even, W may be a little less than Stride.
type Picture struct {
	W, H, Stride int
	Pix          []byte
	Full         bool // values from 0 to 255, not 16 to 235
	BT601        bool // the older colour matrix
	PTS          int64
}

var pool sync.Pool

// NewPicture returns a picture with undefined content.
func NewPicture(w, h int) *Picture {
	stride := (w + 3) &^ 3
	h = (h + 1) &^ 1
	n := stride * h * 3 / 2
	p, _ := pool.Get().(*Picture)
	if p == nil || cap(p.Pix) < n {
		p = &Picture{Pix: make([]byte, n)}
	}
	*p = Picture{W: w, H: h, Stride: stride, Pix: p.Pix[:n]}
	return p
}

// Free lets the memory be used again.
func (p *Picture) Free() { pool.Put(p) }

// copyNV12 fills p from two planes with other strides.
func (p *Picture) copyNV12(y, uv []byte, yStride, uvStride int) {
	for i := 0; i < p.H; i++ {
		copy(p.Pix[i*p.Stride:][:p.Stride], y[i*yStride:])
	}
	c := p.Pix[p.Stride*p.H:]
	for i := 0; i < p.H/2; i++ {
		copy(c[i*p.Stride:][:p.Stride], uv[i*uvStride:])
	}
}

// RGBA converts the picture, for screenshots and tests.
func (p *Picture) RGBA() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, p.W, p.H))
	kr, kb := 0.2126, 0.0722
	if p.BT601 {
		kr, kb = 0.299, 0.114
	}
	c := p.Pix[p.Stride*p.H:]
	clamp := func(v float64) uint8 { return uint8(min(max(v*255+.5, 0), 255)) }
	for y := 0; y < p.H; y++ {
		for x := 0; x < p.W; x++ {
			l := float64(p.Pix[y*p.Stride+x])
			u, v := float64(c[y/2*p.Stride+x&^1])-128, float64(c[y/2*p.Stride+x&^1+1])-128
			if p.Full {
				l, u, v = l/255, u/255, v/255
			} else {
				l, u, v = (l-16)/219, u/224, v/224
			}
			r, b := l+2*(1-kr)*v, l+2*(1-kb)*u
			img.SetRGBA(x, y, color.RGBA{clamp(r), clamp((l - kr*r - kb*b) / (1 - kr - kb)), clamp(b), 255})
		}
	}
	return img
}

// Decoder decodes one stream. Decode takes the frames in order; the pictures
// go to the function given to New, usually before Decode returns.
type Decoder interface {
	Decode(data []byte, pts int64) error
	Name() string
	Close()
}

// Options say where the pictures go.
type Options struct {
	Out    func(*Picture)
	FFmpeg string // the program to fall back to, "" if there is none
	Logf   func(string, ...any)
	Simple bool // no graphics card: it has failed before
	// NoSystem: rather ffmpeg, if there is one. For HEVC and AV1, after ErrLate.
	NoSystem bool
}

// New returns a decoder for "h264", "hevc", "av1" or "jpeg".
func New(codec string, o Options) (Decoder, error) {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	switch codec {
	case "jpeg":
		return jpegDecoder{o.Out}, nil
	case "h264", "hevc", "av1":
		if codec != "h264" && (o.Simple || o.NoSystem) && o.FFmpeg != "" {
			return newFFmpeg(codec, o)
		}
		d, err := newSystem(codec, o)
		if err == nil {
			return d, nil
		}
		if o.FFmpeg == "" {
			return nil, err
		}
		if !errors.Is(err, errNoSystem) {
			o.Logf("decode: %v; using ffmpeg", err)
		}
		return newFFmpeg(codec, o)
	}
	return nil, fmt.Errorf("unknown codec %q", codec)
}

// ErrLate says that a decoder keeps pictures back until the next ones come.
var ErrLate = errors.New("the decoder keeps pictures back")

var errNoSystem = errors.New("this system brings no decoder for it")

type jpegDecoder struct{ out func(*Picture) }

func (jpegDecoder) Name() string { return "JPEG" }
func (jpegDecoder) Close()       {}

func (d jpegDecoder) Decode(data []byte, pts int64) error {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	m, ok := img.(*image.YCbCr)
	if !ok {
		return fmt.Errorf("unexpected kind of JPEG: %T", img)
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	p := NewPicture(w, h)
	p.Full, p.BT601, p.PTS = true, true, pts
	for y := 0; y < p.H; y++ {
		copy(p.Pix[y*p.Stride:][:p.Stride], m.Y[min(y, h-1)*m.YStride:][:w])
	}
	c := p.Pix[p.Stride*p.H:]
	for y := 0; y < p.H/2; y++ {
		row := c[y*p.Stride:][:p.Stride]
		if m.SubsampleRatio == image.YCbCrSubsampleRatio420 {
			at := y * m.CStride
			cb, cr := m.Cb[at:], m.Cr[at:]
			for x := 0; x < (w+1)/2; x++ {
				row[2*x], row[2*x+1] = cb[x], cr[x]
			}
			continue
		}
		for x := 0; x < w; x += 2 {
			at := m.COffset(m.Rect.Min.X+x, m.Rect.Min.Y+min(2*y, h-1))
			row[x], row[x+1] = m.Cb[at], m.Cr[at]
		}
	}
	d.out(p)
	return nil
}
