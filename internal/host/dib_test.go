package host

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func at(t *testing.T, b []byte, x, y int) color.NRGBA {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}

func TestDIBRoundTrip(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	img.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	img.SetNRGBA(2, 1, color.NRGBA{1, 2, 3, 255})
	img.SetNRGBA(1, 0, color.NRGBA{0, 0, 0, 0})
	p, _ := toPNG(img)
	d, err := pngToDIB(p)
	if err != nil {
		t.Fatal(err)
	}
	back, err := dibToPNG(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		x, y int
		want color.NRGBA
	}{{0, 0, color.NRGBA{255, 0, 0, 255}}, {2, 1, color.NRGBA{1, 2, 3, 255}}, {1, 0, color.NRGBA{255, 255, 255, 255}}} {
		if got := at(t, back, c.x, c.y); got != c.want {
			t.Errorf("%d,%d: %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

func header(size, w, h, depth int, comp uint32, rest ...byte) []byte {
	b := make([]byte, size)
	binary.LittleEndian.PutUint32(b, uint32(size))
	binary.LittleEndian.PutUint32(b[4:], uint32(int32(w)))
	binary.LittleEndian.PutUint32(b[8:], uint32(int32(h)))
	binary.LittleEndian.PutUint16(b[14:], uint16(depth))
	binary.LittleEndian.PutUint32(b[16:], comp)
	return append(b, rest...)
}

func TestDIBKinds(t *testing.T) {
	red := color.NRGBA{255, 0, 0, 255}
	masks := []byte{0, 0, 255, 0, 0, 255, 0, 0, 255, 0, 0, 0}
	v5 := header(124, 1, -1, 32, biBitfields, 0, 0, 255, 128)
	copy(v5[40:], append(masks, 0, 0, 0, 255))
	palette := append([]byte{0, 0, 0, 0, 0, 0, 255, 0}, make([]byte, 254*4)...)
	for name, c := range map[string]struct {
		dib  []byte
		want color.NRGBA
	}{
		"24":            {header(40, 1, 1, 24, biRGB, 0, 0, 255, 0), red},
		"32":            {header(40, 1, 1, 32, biRGB, 0, 0, 255, 0), red},
		"32 masks":      {header(40, 1, 1, 32, biBitfields, append(masks, 0, 0, 255, 0)...), red},
		"V5 with alpha": {v5, color.NRGBA{255, 0, 0, 128}},
		"16":            {header(40, 1, 1, 16, biRGB, 0, 0x7C, 0, 0), red},
		"8":             {header(40, 1, 1, 8, biRGB, append(palette, 1, 0, 0, 0)...), red},
		"1":             {header(40, 2, 1, 1, biRGB, 0, 0, 0, 0, 0, 0, 255, 0, 0x80, 0, 0, 0), red},
	} {
		b, err := dibToPNG(c.dib)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := at(t, b, 0, 0); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for _, bad := range [][]byte{nil, header(40, 1, 1, 32, biRGB), header(40, 30000, 30000, 32, biRGB, 1), header(40, 0, 1, 32, biRGB, 1, 2, 3, 4), header(40, 1, 1, 32, biBitfields), header(40, 1, 1, 7, biRGB, 1, 2, 3, 4)} {
		if _, err := dibToPNG(bad); err == nil {
			t.Errorf("took %d bytes of nonsense", len(bad))
		}
	}
}
