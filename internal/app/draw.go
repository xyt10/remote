//go:build windows || darwin || desktop

package app

import (
	"bytes"
	_ "embed"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
	"golang.org/x/text/language"
)

//go:embed files/archivo.ttf
var archivoTTF []byte

// ---- text ----

// The Latin letters and digits are Archivo's; everything else comes from the
// system, which has a good Chinese typeface on Windows and on the Mac.
type fontFile struct {
	path  string
	index int // in a collection
}

var systemFonts = map[string]struct{ regular, bold, mono, symbols []fontFile }{
	"windows": {
		regular: []fontFile{{"msyh.ttc", 0}, {"msyh.ttf", 0}, {"Deng.ttf", 0}, {"simhei.ttf", 0}, {"simsun.ttc", 0}, {"msjh.ttc", 0}, {"YuGothM.ttc", 0}, {"segoeui.ttf", 0}},
		bold:    []fontFile{{"msyhbd.ttc", 0}, {"msyhbd.ttf", 0}, {"Dengb.ttf", 0}, {"simhei.ttf", 0}, {"msjhbd.ttc", 0}},
		mono:    []fontFile{{"consola.ttf", 0}},
		symbols: []fontFile{{"seguisym.ttf", 0}},
	},
	"darwin": {
		regular: []fontFile{{"/System/Library/Fonts/PingFang.ttc", 3}, {"/System/Library/Fonts/Hiragino Sans GB.ttc", 0}, {"/System/Library/Fonts/STHeiti Light.ttc", 1}, {"/System/Library/Fonts/Supplemental/Arial Unicode.ttf", 0}},
		bold:    []fontFile{{"/System/Library/Fonts/Hiragino Sans GB.ttc", 2}, {"/System/Library/Fonts/STHeiti Medium.ttc", 1}},
		mono:    []fontFile{{"/System/Library/Fonts/Menlo.ttc", 0}},
		symbols: []fontFile{{"/System/Library/Fonts/Apple Symbols.ttf", 0}, {"/System/Library/Fonts/Supplemental/Arial Unicode.ttf", 0}},
	},
	"linux": {
		regular: []fontFile{{"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 2}, {"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc", 2}, {"/usr/share/fonts/google-noto-cjk/NotoSansCJK-Regular.ttc", 2}, {"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc", 0}, {"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc", 0}},
		bold:    []fontFile{{"/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc", 2}, {"/usr/share/fonts/noto-cjk/NotoSansCJK-Bold.ttc", 2}, {"/usr/share/fonts/google-noto-cjk/NotoSansCJK-Bold.ttc", 2}},
		mono:    []fontFile{{"/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf", 0}},
		symbols: []fontFile{{"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", 0}, {"/usr/share/fonts/TTF/DejaVuSans.ttf", 0}, {"/usr/share/fonts/dejavu-sans-fonts/DejaVuSans.ttf", 0}},
	},
}

var fonts struct {
	latin, regular, bold, mono *text.GoTextFaceSource
	symbols                    *text.GoTextFaceSource // the keys of a Mac: ⌘ ⌥ ⇧ ⌃
	faces                      map[style]text.Face
	widths                     map[measured]float64
	wraps                      map[wrapped][]string
}

type measured struct {
	s  string
	st style
}
type wrapped struct {
	measured
	w float64
}

func loadFont(list []fontFile) *text.GoTextFaceSource {
	for _, f := range list {
		p := f.path
		if runtime.GOOS == "windows" {
			p = filepath.Join(os.Getenv("SystemRoot"), "Fonts", p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if strings.HasSuffix(p, ".ttc") {
			if all, err := text.NewGoTextFaceSourcesFromCollection(bytes.NewReader(b)); err == nil && len(all) > 0 {
				return all[min(f.index, len(all)-1)]
			}
		} else if s, err := text.NewGoTextFaceSource(bytes.NewReader(b)); err == nil {
			return s
		}
	}
	return nil
}

func loadFonts() error {
	var err error
	if fonts.latin, err = text.NewGoTextFaceSource(bytes.NewReader(archivoTTF)); err != nil {
		return err
	}
	list := systemFonts[runtime.GOOS]
	fonts.regular, fonts.bold, fonts.mono = loadFont(list.regular), loadFont(list.bold), loadFont(list.mono)
	fonts.symbols = loadFont(list.symbols)
	fonts.faces = map[style]text.Face{}
	fonts.widths = map[measured]float64{}
	fonts.wraps = map[wrapped][]string{}
	return nil
}

var (
	tagWeight = text.MustParseTag("wght")
	tagWidth  = text.MustParseTag("wdth")
)

// face returns the typeface for a style whose size is in pixels.
func face(st style) text.Face {
	st.spacing = 0
	if f, ok := fonts.faces[st]; ok {
		return f
	}
	if len(fonts.faces) > 400 { // the scale changed often
		clear(fonts.faces)
	}
	latin := &text.GoTextFace{Source: fonts.latin, Size: st.size}
	latin.SetVariation(tagWeight, float32(st.weight))
	latin.SetVariation(tagWidth, float32(st.stretch))
	if st.mono && fonts.mono != nil {
		latin = &text.GoTextFace{Source: fonts.mono, Size: st.size * .94}
	}
	only := text.NewLimitedFace(latin) // Chinese text keeps its own punctuation
	only.AddUnicodeRange(0x20, 0x7e)
	only.AddUnicodeRange(0xa0, 0xff)
	faces := []text.Face{only}
	if fonts.symbols != nil {
		keys := text.NewLimitedFace(&text.GoTextFace{Source: fonts.symbols, Size: st.size})
		for _, r := range "⌘⌥⇧⌃" {
			keys.AddUnicodeRange(r, r)
		}
		faces = append(faces, keys)
	}
	if src := fonts.regular; src != nil {
		if st.weight >= 600 && fonts.bold != nil {
			src = fonts.bold
		}
		faces = append(faces, &text.GoTextFace{Source: src, Size: st.size, Language: language.SimplifiedChinese})
	}
	faces = append(faces, latin)
	var f text.Face = latin
	if m, err := text.NewMultiFace(faces...); err == nil {
		f = m
	}
	fonts.faces[st] = f
	return f
}

func measure(s string, st style) float64 {
	if s == "" {
		return 0
	}
	k := measured{s, st}
	if w, ok := fonts.widths[k]; ok {
		return w
	}
	if len(fonts.widths) > 4000 {
		clear(fonts.widths)
	}
	big := st // hinting apart, widths grow with the size
	big.size = st.size * 2
	w := text.Advance(s, face(big))/2 + st.spacing*st.size*float64(utf8.RuneCountInString(s))
	fonts.widths[k] = w
	return w
}

// indexAt finds the place in s that is x to the right of its start.
func indexAt(s string, x float64, st style) int {
	last := 0.0
	for i := range s {
		if i == 0 {
			continue
		}
		w := measure(s[:i], st)
		if x < (last+w)/2 {
			return prevRune(s, i)
		}
		last = w
	}
	if x < (last+measure(s, st))/2 {
		return prevRune(s, len(s))
	}
	return len(s)
}

func prevRune(s string, i int) int {
	_, n := utf8.DecodeLastRuneInString(s[:i])
	return i - n
}
func nextRune(s string, i int) int {
	_, n := utf8.DecodeRuneInString(s[i:])
	return i + n
}

// cut shortens a line that is too long.
func cut(s string, w float64, st style) string {
	if measure(s, st) <= w+.5 {
		return s
	}
	for s != "" && measure(s+"…", st) > w {
		s = s[:prevRune(s, len(s))]
	}
	return s + "…"
}

// wrap breaks text into lines: between Chinese characters, and between words
// otherwise.
func wrap(s string, w float64, st style) []string {
	k := wrapped{measured{s, st}, w}
	if l, ok := fonts.wraps[k]; ok {
		return l
	}
	if len(fonts.wraps) > 1000 {
		clear(fonts.wraps)
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line, at := "", 0
		for at < len(para) {
			end := wordEnd(para, at)
			word := para[at:end]
			for line == "" && measure(strings.TrimRight(word, " "), st) > w && utf8.RuneCountInString(word) > 1 {
				word = word[:prevRune(word, len(word))] // a word longer than a line
				end = at + len(word)
			}
			if line != "" && measure(strings.TrimRight(line+word, " "), st) > w {
				out = append(out, strings.TrimRight(line, " "))
				line = ""
				continue
			}
			line += word
			at = end
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	fonts.wraps[k] = out
	return out
}

func wordEnd(s string, at int) int {
	wide := func(r rune) bool { return r >= 0x2e80 }
	closing := func(r rune) bool {
		return strings.ContainsRune("，。、；：？！）》」』”’…,.;:?!)%", r)
	}
	opening := func(r rune) bool { return strings.ContainsRune("（《「『“‘(", r) }
	i, prev := at, rune(0)
	for i < len(s) {
		r, n := utf8.DecodeRuneInString(s[i:])
		if i > at && !closing(r) && !opening(prev) &&
			(wide(r) || wide(prev) || unicode.IsSpace(prev) && !unicode.IsSpace(r)) {
			break
		}
		prev = r
		i += n
	}
	return i
}

// ---- icons ----

// The icons are drawn in a square of 20 with a line of 1.8.
var icons = map[string]string{
	"power":  "M10 2.5v7M6 4.9a6.4 6.4 0 1 0 8 0",
	"keys":   "M3.8 4.5h12.4a2 2 0 0 1 2 2v7a2 2 0 0 1 -2 2h-12.4a2 2 0 0 1 -2 -2v-7a2 2 0 0 1 2 -2zM5 8h.01M8.3 8h.01M11.7 8h.01M15 8h.01M6.5 12h7",
	"folder": "M2 15V5.5A1.5 1.5 0 0 1 3.5 4H7.5l2 2.3h7A1.5 1.5 0 0 1 18 7.8V15a1.5 1.5 0 0 1 -1.5 1.5h-13A1.5 1.5 0 0 1 2 15z",
	"file":   "M11.5 2.5H6A1.5 1.5 0 0 0 4.5 4v12A1.5 1.5 0 0 0 6 17.5h8a1.5 1.5 0 0 0 1.5 -1.5V6.5zM11.5 2.5v4h4",
	"mouse":  "M10 2a5 5 0 0 1 5 5v6a5 5 0 0 1 -10 0v-6a5 5 0 0 1 5 -5zM10 5.5v3",
	"stats":  "M3.5 16.5v-5M10 16.5v-13M16.5 16.5v-8",
	"full":   "M3 7.5V3h4.5M12.5 3H17v4.5M17 12.5V17h-4.5M7.5 17H3v-4.5",
	"up":     "M10 16V4.5M5 9l5 -5 5 5",
	"home":   "M3 9.5L10 3.5l7 6M5 8.5V16.5h10V8.5",
	"lock":   "M5.8 9h8.4a1.8 1.8 0 0 1 1.8 1.8v4.9a1.8 1.8 0 0 1 -1.8 1.8h-8.4a1.8 1.8 0 0 1 -1.8 -1.8v-4.9a1.8 1.8 0 0 1 1.8 -1.8zM6.7 9V6a3.3 3.3 0 0 1 6.6 0v3",
	"text":   "M4 6V4h12v2M10 4v12M7.5 16h5",
	"check":  "M4.5 10.5l3.8 3.8 7.2 -8.2",
	"down":   "M5 8l5 5 5 -5",
	"close":  "M5 5l10 10M15 5l-10 10",
	"gear":   "M3 6h7M14.5 6h2.5M3 14h2.5M10 14h7M12.2 3.8a2.2 2.2 0 1 0 .01 0zM7.8 11.8a2.2 2.2 0 1 0 .01 0z",
	"screen": "M3.5 3.5h13a1.5 1.5 0 0 1 1.5 1.5v7.5a1.5 1.5 0 0 1 -1.5 1.5h-13a1.5 1.5 0 0 1 -1.5 -1.5v-7.5a1.5 1.5 0 0 1 1.5 -1.5zM7 17h6",
	"more":   "M4.5 10h.01M10 10h.01M15.5 10h.01",
	"plus":   "M10 4v12M4 10h12",
	"camera": "M3.5 6h2.7l1.3 -2h5l1.3 2h2.7a1.5 1.5 0 0 1 1.5 1.5v7a1.5 1.5 0 0 1 -1.5 1.5h-13a1.5 1.5 0 0 1 -1.5 -1.5v-7a1.5 1.5 0 0 1 1.5 -1.5zM10 8a2.8 2.8 0 1 0 .01 0z",
	"copy":   "M8 7h7a1.5 1.5 0 0 1 1.5 1.5v7a1.5 1.5 0 0 1 -1.5 1.5h-7a1.5 1.5 0 0 1 -1.5 -1.5v-7a1.5 1.5 0 0 1 1.5 -1.5zM4 12.5a1 1 0 0 1 -.6 -1v-7a1.5 1.5 0 0 1 1.5 -1.5h7a1 1 0 0 1 1 .6",
	"eye":    "M2 10c2 -3.6 4.8 -5.4 8 -5.4s6 1.8 8 5.4c-2 3.6 -4.8 5.4 -8 5.4s-6 -1.8 -8 -5.4zM10 7.4a2.6 2.6 0 1 0 .01 0zM3 17L17 3",
	"sound":  "M3 8v4h3l4 3.5v-11l-4 3.5zM13 7.5a4 4 0 0 1 0 5M15.3 5a7.4 7.4 0 0 1 0 10",
	"swap":   "M4 7h11l-3 -3M16 13h-11l3 3",
}

var iconPaths = map[string]*vector.Path{}

func iconPath(name string) *vector.Path {
	p := iconPaths[name]
	if p == nil {
		p = parsePath(icons[name])
		iconPaths[name] = p
	}
	return p
}

// parsePath reads the path language of SVG, as far as the icons use it.
func parsePath(d string) *vector.Path {
	p := &vector.Path{}
	var nums []float64
	var x, y, sx, sy float64
	i := 0
	number := func() (float64, bool) {
		for i < len(d) && (d[i] == ' ' || d[i] == ',') {
			i++
		}
		j, dot := i, false
		for j < len(d) && (d[j] >= '0' && d[j] <= '9' || d[j] == '-' && j == i || d[j] == '.' && !dot) {
			dot = dot || d[j] == '.'
			j++
		}
		v, err := strconv.ParseFloat(d[i:j], 64)
		if err != nil {
			return 0, false
		}
		i = j
		return v, true
	}
	need := map[byte]int{'M': 2, 'L': 2, 'H': 1, 'V': 1, 'A': 7, 'C': 6, 'S': 4, 'Z': 0}
	var cx, cy float64 // the last control point, for S
	for i < len(d) {
		if d[i] == ' ' {
			i++
			continue
		}
		c := d[i]
		i++
		up := c &^ 0x20
		rel := c != up
		for first := true; ; first = false {
			nums = nums[:0]
			for len(nums) < need[up] {
				v, ok := number()
				if !ok {
					break
				}
				nums = append(nums, v)
			}
			if len(nums) < need[up] || up == 'Z' && !first {
				break
			}
			ox, oy := 0.0, 0.0
			if rel {
				ox, oy = x, y
			}
			px, py := cx, cy
			switch up {
			case 'M':
				x, y = ox+nums[0], oy+nums[1]
				sx, sy = x, y
				p.MoveTo(float32(x), float32(y))
				up = 'L' // more pairs are lines
			case 'L':
				x, y = ox+nums[0], oy+nums[1]
				p.LineTo(float32(x), float32(y))
			case 'H':
				x = ox + nums[0]
				p.LineTo(float32(x), float32(y))
			case 'V':
				y = oy + nums[0]
				p.LineTo(float32(x), float32(y))
			case 'C', 'S':
				x1, y1 := 2*x-px, 2*y-py
				if up == 'C' {
					x1, y1 = ox+nums[0], oy+nums[1]
					nums = nums[2:]
				}
				cx, cy = ox+nums[0], oy+nums[1]
				x, y = ox+nums[2], oy+nums[3]
				p.CubicTo(float32(x1), float32(y1), float32(cx), float32(cy), float32(x), float32(y))
			case 'A':
				ex, ey := ox+nums[5], oy+nums[6]
				arc(p, x, y, nums[0], nums[3] != 0, nums[4] != 0, ex, ey)
				x, y = ex, ey
			case 'Z':
				p.Close()
				x, y = sx, sy
			}
			if up != 'C' && up != 'S' {
				cx, cy = x, y
			}
		}
	}
	return p
}

// arc adds a circular arc from x0, y0 to x1, y1.
func arc(p *vector.Path, x0, y0, r float64, large, sweep bool, x1, y1 float64) {
	dx, dy := (x1-x0)/2, (y1-y0)/2
	h := math.Hypot(dx, dy)
	r = max(r, h)
	off := math.Sqrt(max(0, r*r-h*h)) / max(h, 1e-9)
	if large == sweep {
		off = -off
	}
	cx, cy := x0+dx-off*dy, y0+dy+off*dx
	a0, a1 := math.Atan2(y0-cy, x0-cx), math.Atan2(y1-cy, x1-cx)
	if sweep && a1 <= a0 {
		a1 += 2 * math.Pi
	} else if !sweep && a1 >= a0 {
		a1 -= 2 * math.Pi
	}
	n := int(math.Ceil(math.Abs(a1-a0)/(math.Pi/12))) + 1
	for i := 1; i <= n; i++ {
		a := a0 + (a1-a0)*float64(i)/float64(n)
		p.LineTo(float32(cx+r*math.Cos(a)), float32(cy+r*math.Sin(a)))
	}
}

// ---- painting ----

// paint draws the operations; video draws a picture.
func paint(dst *ebiten.Image, ops []op, scale float64, video func(dst *ebiten.Image, r rect)) {
	bounds := dst.Bounds()
	for i := range ops {
		o := &ops[i]
		c := image.Rect(int(math.Round(o.clip.x*scale)), int(math.Round(o.clip.y*scale)),
			int(math.Round((o.clip.x+o.clip.w)*scale)), int(math.Round((o.clip.y+o.clip.h)*scale))).Intersect(bounds)
		if c.Empty() {
			continue
		}
		on := dst
		if c != bounds {
			on = dst.SubImage(c).(*ebiten.Image)
		}
		r := rect{o.r.x * scale, o.r.y * scale, o.r.w * scale, o.r.h * scale}
		var opts vector.DrawPathOptions
		opts.AntiAlias = true
		opts.ColorScale.ScaleWithColor(o.col)
		switch o.kind {
		case opFill:
			if o.radius <= 0 {
				r = snap(r)
				vector.FillRect(on, float32(r.x), float32(r.y), float32(r.w), float32(r.h), o.col, false)
				continue
			}
			vector.FillPath(on, roundRect(snap(r), o.radius*scale), nil, &opts)
		case opStroke:
			vector.StrokePath(on, roundRect(r, o.radius*scale), &vector.StrokeOptions{Width: float32(o.width * scale), MiterLimit: 4}, &opts)
		case opIcon:
			p := &vector.Path{}
			var g ebiten.GeoM
			g.Scale(r.w/20, r.h/20)
			g.Translate(r.x, r.y)
			p.AddPath(iconPath(o.s), &vector.AddPathOptions{GeoM: g})
			vector.StrokePath(on, p, &vector.StrokeOptions{Width: float32(1.8 * r.w / 20), LineCap: vector.LineCapRound, LineJoin: vector.LineJoinRound}, &opts)
		case opText:
			drawText(on, o, r, scale)
		case opVideo:
			video(on, r)
		}
	}
}

// snap puts edges between pixels, so that they are sharp.
func snap(r rect) rect {
	x, y := math.Round(r.x), math.Round(r.y)
	return rect{x, y, max(1, math.Round(r.x+r.w)-x), max(1, math.Round(r.y+r.h)-y)}
}

func drawText(on *ebiten.Image, o *op, r rect, scale float64) {
	st := o.style
	st.size *= scale
	f := face(st)
	base := math.Round(r.y + r.h/2 + st.size*.355)
	op := &text.DrawOptions{}
	op.ColorScale.ScaleWithColor(o.col)
	op.GeoM.Translate(math.Round(r.x), base-f.Metrics().HAscent)
	if st.spacing == 0 {
		text.Draw(on, o.s, f, op)
		return
	}
	for _, c := range o.s {
		text.Draw(on, string(c), f, op)
		op.GeoM.Translate(text.Advance(string(c), f)+st.spacing*st.size, 0)
	}
}

func roundRect(r rect, rad float64) *vector.Path {
	p := &vector.Path{}
	rad = min(rad, r.w/2, r.h/2)
	x, y, w, h, q := float32(r.x), float32(r.y), float32(r.w), float32(r.h), float32(rad)
	if q <= 0 {
		p.MoveTo(x, y)
		p.LineTo(x+w, y)
		p.LineTo(x+w, y+h)
		p.LineTo(x, y+h)
		p.Close()
		return p
	}
	p.MoveTo(x+q, y)
	p.LineTo(x+w-q, y)
	p.ArcTo(x+w, y, x+w, y+q, q)
	p.LineTo(x+w, y+h-q)
	p.ArcTo(x+w, y+h, x+w-q, y+h, q)
	p.LineTo(x+q, y+h)
	p.ArcTo(x, y+h, x, y+h-q, q)
	p.LineTo(x, y+q)
	p.ArcTo(x, y, x+q, y, q)
	p.Close()
	return p
}

// caretBounds is where the input method puts its window, in pixels.
func caretBounds(r rect) image.Rectangle {
	s := pixelScale
	return image.Rect(int(r.x*s), int(r.y*s), int((r.x+max(1, r.w))*s), int((r.y+r.h)*s))
}

// pixelScale is how many pixels a device independent one has.
var pixelScale = 1.0
