//go:build windows || darwin || desktop

package app

import (
	"image"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/decode"
)

// screenImage is a picture on the graphics card: the bytes of NV12, four to
// a pixel. The shader puts the colours together, and scales.
type screenImage struct {
	img    *ebiten.Image
	last   *decode.Picture // for screenshots
	w, h   int
	rows   int
	stride int
	full   float32
	bt601  bool
	n      uint64
}

func (s *screenImage) set(p *decode.Picture) {
	w, h := p.Stride/4, p.H*3/2
	if s.img == nil || s.img.Bounds().Dx() != w || s.img.Bounds().Dy() != h {
		if s.img != nil {
			s.img.Deallocate()
		}
		s.img = ebiten.NewImageWithOptions(image.Rect(0, 0, w, h), &ebiten.NewImageOptions{Unmanaged: true})
	}
	s.img.WritePixels(p.Pix)
	s.w, s.h, s.rows, s.stride, s.bt601 = p.W, p.H, p.H, p.Stride, p.BT601
	s.full = 0
	if p.Full {
		s.full = 1
	}
	s.n++
	if s.last != nil {
		s.last.Free()
	}
	s.last = p
}

const shaderSource = `//kage:unit pixels
package main

var Size vec2   // of the picture
var Rows float  // of brightness
var Full float
var K vec2      // kr, kb

func byteAt(x, y float) float {
	o := imageSrc0Origin()
	c := imageSrc0UnsafeAt(o + vec2(floor(x/4)+0.5, y+0.5))
	i := mod(x, 4)
	if i < 0.5 {
		return c.r
	} else if i < 1.5 {
		return c.g
	} else if i < 2.5 {
		return c.b
	}
	return c.a
}

func luma(x, y float) float {
	return byteAt(clamp(x, 0, Size.x-1), clamp(y, 0, Size.y-1))
}

func chroma(x, y float) vec2 {
	x = clamp(x, 0, ceil(Size.x/2)-1)
	y = clamp(y, 0, ceil(Size.y/2)-1) + Rows
	// Both bytes are in one pixel.
	c := imageSrc0UnsafeAt(imageSrc0Origin() + vec2(floor(x/2)+0.5, y+0.5))
	if mod(x, 2) < 0.5 {
		return c.rg
	}
	return c.ba
}

func Fragment(dst vec4, src vec2, color vec4) vec4 {
	p := color.xy - 0.5
	b := floor(p)
	f := p - b
	l := mix(mix(luma(b.x, b.y), luma(b.x+1, b.y), f.x), mix(luma(b.x, b.y+1), luma(b.x+1, b.y+1), f.x), f.y)
	p = vec2(color.x/2-0.25, color.y/2-0.5)
	b = floor(p)
	f = p - b
	c := mix(mix(chroma(b.x, b.y), chroma(b.x+1, b.y), f.x), mix(chroma(b.x, b.y+1), chroma(b.x+1, b.y+1), f.x), f.y) - 128.0/255.0
	if Full < 0.5 {
		l = (l*255 - 16) / 219
		c = c * 255 / 224
	}
	r := l + 2*(1-K.x)*c.y
	bl := l + 2*(1-K.y)*c.x
	g := (l - K.x*r - K.y*bl) / (1 - K.x - K.y)
	return vec4(clamp(vec3(r, g, bl), 0, 1), 1)
}
`

var screenShader *ebiten.Shader

// paint draws the picture into r, in pixels.
func (v *view) paint(dst *ebiten.Image, r rect) {
	s := &v.screen
	if s.img == nil {
		return
	}
	if screenShader == nil {
		sh, err := ebiten.NewShader([]byte(shaderSource))
		if err != nil {
			panic(err)
		}
		screenShader = sh
	}
	r = snap(r)
	k := []float32{0.2126, 0.0722}
	if s.bt601 {
		k = []float32{0.299, 0.114}
	}
	at := func(x, y, u, v float64) ebiten.Vertex {
		return ebiten.Vertex{DstX: float32(x), DstY: float32(y), ColorR: float32(u), ColorG: float32(v), ColorB: 0, ColorA: 1}
	}
	w, h := float64(s.w), float64(s.h)
	dst.DrawTrianglesShader([]ebiten.Vertex{at(r.x, r.y, 0, 0), at(r.x+r.w, r.y, w, 0), at(r.x, r.y+r.h, 0, h), at(r.x+r.w, r.y+r.h, w, h)},
		[]uint16{0, 1, 2, 1, 3, 2}, screenShader, &ebiten.DrawTrianglesShaderOptions{
			Blend:    ebiten.BlendCopy,
			Uniforms: map[string]any{"Size": []float32{float32(s.w), float32(s.h)}, "Rows": float32(s.rows), "Full": s.full, "K": k},
			Images:   [4]*ebiten.Image{s.img},
		})
}
