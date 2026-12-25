//go:build windows || darwin || desktop

package app

import (
	"image/color"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/exp/textinput"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
)

// A small immediate mode toolkit. Every frame the pages describe themselves
// from top to bottom; what they describe becomes a list of drawing
// operations, and the screen is only painted again when the list changes.
// All sizes are in device independent pixels.

type rect struct{ x, y, w, h float64 }

func (r rect) has(x, y float64) bool {
	return x >= r.x && y >= r.y && x < r.x+r.w && y < r.y+r.h
}
func (r rect) inset(d float64) rect { return rect{r.x + d, r.y + d, r.w - 2*d, r.h - 2*d} }
func (r rect) and(o rect) rect {
	x, y := max(r.x, o.x), max(r.y, o.y)
	return rect{x, y, max(0, min(r.x+r.w, o.x+o.w)-x), max(0, min(r.y+r.h, o.y+o.h)-y)}
}

type opKind uint8

const (
	opFill   opKind = iota // rounded rectangle
	opStroke               // its outline
	opText                 // s at r.x, r.y
	opIcon                 // the icon named s in r
	opVideo                // the picture number n in r
)

type op struct {
	kind   opKind
	r      rect
	clip   rect
	radius float64
	width  float64 // of an outline
	col    color.NRGBA
	s      string
	style  style
	n      uint64
}

// style is how text looks.
type style struct {
	size, weight, stretch float64
	spacing               float64 // between letters, in em
	mono                  bool
}

var (
	styleText  = style{size: 15, weight: 400, stretch: 100}
	styleSmall = style{size: 13.5, weight: 400, stretch: 100}
	styleBold  = style{size: 15, weight: 600, stretch: 100}
	styleBtn   = style{size: 14.5, weight: 500, stretch: 100}
	styleH2    = style{size: 19, weight: 650, stretch: 100}
	styleH3    = style{size: 18, weight: 650, stretch: 100}
	styleBrand = style{size: 21, weight: 700, stretch: 118}
	styleName  = style{size: 25, weight: 650, stretch: 112}
	stylePIN   = style{size: 50, weight: 700, stretch: 118, spacing: .14}
	styleMono  = style{size: 14, weight: 400, stretch: 100, mono: true}
)

func (s style) lineHeight() float64 { return math.Round(s.size * 1.5) }

// theme: every computer is drawn as a monitor whose screen is lit when the
// computer can be reached. Amber means "on", and is used only for lit
// screens and for the one button that turns something on.
type theme struct {
	wall, panel, line, ink, muted, link, ok, bad, field color.NRGBA
	bezel, dark, onDark, onDarkMuted                    color.NRGBA
	lit, litHover, onLit, onLitMuted                    color.NRGBA
}

func hex(v uint32) color.NRGBA { return color.NRGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255} }
func alpha(c color.NRGBA, a float64) color.NRGBA {
	c.A = uint8(math.Round(float64(c.A) * a))
	return c
}
func mix(a, b color.NRGBA, t float64) color.NRGBA {
	f := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t)) }
	return color.NRGBA{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B), f(a.A, b.A)}
}

var lightTheme = theme{
	wall: hex(0xdde6e3), panel: hex(0xeef3f1), line: hex(0xbccbc8), ink: hex(0x14313a), muted: hex(0x4a666b),
	link: hex(0x0b6470), ok: hex(0x17734a), bad: hex(0xa8332a), field: hex(0xffffff),
	bezel: hex(0x14313a), dark: hex(0x1f434d), onDark: hex(0xedf3f0), onDarkMuted: hex(0xb3c9ca),
	lit: hex(0xf4b63f), litHover: hex(0xffc65a), onLit: hex(0x2a1d00), onLitMuted: hex(0x54400d),
}

var darkTheme = theme{
	wall: hex(0x17353e), panel: hex(0x20444e), line: hex(0x3a606a), ink: hex(0xedf3f0), muted: hex(0xa9c1c3),
	link: hex(0x8fd3d6), ok: hex(0x6fd6a4), bad: hex(0xffa594), field: hex(0x122b33),
	bezel: hex(0x081a20), dark: hex(0x102a32), onDark: hex(0xedf3f0), onDarkMuted: hex(0xb3c9ca),
	lit: hex(0xf4b63f), litHover: hex(0xffc65a), onLit: hex(0x2a1d00), onLitMuted: hex(0x54400d),
}

// input is what the mouse and keyboard did since the last frame.
type input struct {
	x, y              float64
	pressed, released bool // left button
	down              bool
	menu              bool // right button pressed
	wheel             float64
	keys              []ebiten.Key // pressed, with repeats
	shift, ctrl       bool         // ctrl is ⌘ on a Mac
}

type ui struct {
	theme
	in   input
	w, h float64
	now  time.Time
	mac  bool

	ops, last []op
	clip      rect
	enabled   bool // the layer being described gets input
	cursor    ebiten.CursorShapeType

	active   string // id of what the mouse went down on
	focus    string // id with the keyboard
	byKeys   bool   // the focus got there by keyboard: show it
	focusIDs []string
	wantNext int // Tab pressed: -1, 1
	popup    func()
	popupID  string
	popupNew bool
	fields   map[string]*field
	scrolls  map[string]*scroll
	busy     bool // something moves: paint again soon

	readClipboard  func() string
	writeClipboard func(string)
}

func newUI() *ui {
	return &ui{theme: lightTheme, fields: map[string]*field{}, scrolls: map[string]*scroll{}}
}

func (u *ui) begin(w, h float64, in input, now time.Time) {
	u.last, u.ops = u.ops, u.last[:0]
	u.w, u.h, u.in, u.now = w, h, in, now
	u.clip = rect{0, 0, w, h}
	u.cursor = ebiten.CursorShapeDefault
	u.focusIDs = u.focusIDs[:0]
	u.busy = false
	u.enabled = true
	if in.pressed {
		u.byKeys = false
	}
	for _, k := range in.keys {
		if k == ebiten.KeyTab {
			u.wantNext = 1
			if in.shift {
				u.wantNext = -1
			}
		}
	}
}

// end returns whether anything changed.
func (u *ui) end() bool {
	if u.wantNext != 0 && len(u.focusIDs) > 0 {
		i := slices.Index(u.focusIDs, u.focus)
		if i < 0 && u.wantNext < 0 {
			i = 0
		}
		u.focus, u.byKeys = u.focusIDs[(i+u.wantNext+len(u.focusIDs))%len(u.focusIDs)], true
	}
	u.wantNext = 0
	if u.in.released || !u.in.down {
		u.active = ""
	}
	for id, f := range u.fields {
		if !f.seen {
			f.in.Blur()
			delete(u.fields, id)
		}
		f.seen = false
	}
	return !slices.Equal(u.ops, u.last)
}

func (u *ui) add(o op) {
	o.clip = u.clip
	if o.clip.w <= 0 || o.clip.h <= 0 {
		return
	}
	if o.kind != opText && o.r.and(o.clip) == (rect{}) {
		return
	}
	u.ops = append(u.ops, o)
}

func (u *ui) fill(r rect, radius float64, c color.NRGBA) {
	u.add(op{kind: opFill, r: r, radius: radius, col: c})
}
func (u *ui) stroke(r rect, radius, width float64, c color.NRGBA) {
	u.add(op{kind: opStroke, r: r, radius: radius, width: width, col: c})
}
func (u *ui) icon(name string, r rect, c color.NRGBA) {
	u.add(op{kind: opIcon, r: r, s: name, col: c})
}

// text writes one line with its top left corner at x, y and returns its
// width.
func (u *ui) text(s string, x, y float64, st style, c color.NRGBA) float64 {
	if s == "" {
		return 0
	}
	w := measure(s, st)
	u.add(op{kind: opText, r: rect{x, y, w, st.lineHeight()}, s: s, style: st, col: c})
	return w
}

// textIn writes one line in the middle of a height, cut to a width.
func (u *ui) textIn(s string, r rect, st style, c color.NRGBA) float64 {
	return u.text(cut(s, r.w, st), r.x, r.y+(r.h-st.lineHeight())/2, st, c)
}

// para writes text broken into lines and returns its height.
func (u *ui) para(s string, x, y, w float64, st style, c color.NRGBA) float64 {
	lines := wrap(s, w, st)
	for i, l := range lines {
		u.text(l, x, y+float64(i)*st.lineHeight(), st, c)
	}
	return float64(len(lines)) * st.lineHeight()
}

// within restricts drawing and the mouse to r while f runs.
func (u *ui) within(r rect, f func()) {
	old := u.clip
	u.clip = u.clip.and(r)
	f()
	u.clip = old
}

func (u *ui) over(r rect) bool {
	return u.enabled && r.has(u.in.x, u.in.y) && u.clip.has(u.in.x, u.in.y)
}

// click handles the mouse and the keyboard for something that can be pressed.
func (u *ui) click(id string, r rect, enabled bool) (hover, clicked bool) {
	if !enabled {
		return false, false
	}
	if u.enabled {
		u.focusIDs = append(u.focusIDs, id)
	}
	hover = u.over(r)
	if hover {
		u.cursor = ebiten.CursorShapePointer
		if u.in.pressed {
			u.active, u.focus = id, id
		}
		if u.in.released && u.active == id {
			clicked = true
		}
	}
	if u.enabled && u.focus == id && (u.key(ebiten.KeyEnter) || u.key(ebiten.KeyNumpadEnter) || u.key(ebiten.KeySpace)) {
		clicked = true
	}
	return hover, clicked
}

// key tells whether a key was pressed, and takes it.
func (u *ui) key(k ebiten.Key) bool {
	i := slices.Index(u.in.keys, k)
	if i < 0 || !u.enabled {
		return false
	}
	u.in.keys = slices.Delete(u.in.keys, i, i+1)
	return true
}

func (u *ui) ring(id string, r rect, radius float64) {
	if u.focus == id && u.byKeys && u.enabled {
		u.stroke(r.inset(-3), radius+3, 2.5, u.link)
	}
}

type buttonKind int

const (
	btnPlain buttonKind = iota
	btnPrimary
	btnDanger
	btnQuiet // no outline
)

type buttonOpts struct {
	kind     buttonKind
	icon     string
	disabled bool
	small    bool
}

const btnHeight = 38

func (u *ui) buttonWidth(label string, o buttonOpts) float64 {
	w := measure(label, styleBtn) + 32
	if o.kind == btnPrimary {
		w = measure(label, style{styleBtn.size, 650, 100, 0, false}) + 32
	}
	if o.icon != "" {
		w += 18
		if label != "" {
			w += 7
		} else {
			w = btnHeight
		}
	}
	return math.Ceil(w)
}

// button puts a button at x, y and returns its width and whether it was
// pressed.
func (u *ui) button(id, label string, x, y float64, o buttonOpts) (float64, bool) {
	r := rect{x, y, u.buttonWidth(label, o), btnHeight}
	return r.w, u.buttonIn(id, label, r, o)
}

func (u *ui) buttonIn(id, label string, r rect, o buttonOpts) bool {
	hover, clicked := u.click(id, r, !o.disabled)
	st, col := styleBtn, u.ink
	switch o.kind {
	case btnPrimary:
		bg := u.lit
		if hover {
			bg = u.litHover
		}
		if o.disabled {
			bg = alpha(bg, .5)
		}
		u.fill(r, 9, bg)
		st.weight, col = 650, u.onLit
	case btnQuiet:
		if hover {
			u.fill(r, 9, alpha(u.ink, .08))
		}
	default:
		if o.kind == btnDanger {
			col = u.bad
		}
		line := u.line
		if hover {
			line = u.muted
		}
		u.stroke(r.inset(.75), 8.25, 1.5, line)
	}
	if o.disabled {
		col = alpha(col, .55)
	}
	w := measure(label, st)
	if o.icon != "" {
		w += 18
		if label != "" {
			w += 7
		}
	}
	x := r.x + (r.w-w)/2
	if o.icon != "" {
		u.icon(o.icon, rect{x, r.y + r.h/2 - 9, 18, 18}, col)
		x += 25
	}
	u.textIn(label, rect{x, r.y, r.w, r.h}, st, col)
	u.ring(id, r, 9)
	return clicked
}

// link is text that can be pressed.
func (u *ui) linkText(id, label string, x, y float64, st style) (float64, bool) {
	w := measure(label, st)
	r := rect{x, y, w, st.lineHeight()}
	hover, clicked := u.click(id, r, true)
	u.text(label, x, y, st, u.link)
	if hover {
		u.fill(rect{x, y + st.lineHeight() - 2, w, 1.2}, 0, u.link)
	}
	u.ring(id, r, 3)
	return w, clicked
}

// check is a check box with text; it returns its height.
func (u *ui) check(id, label string, x, y, w float64, v *bool) (h float64, changed bool) {
	lines := wrap(label, w-28, styleText)
	h = float64(len(lines)) * styleText.lineHeight()
	_, clicked := u.click(id, rect{x, y, w, h}, true)
	box := rect{x, y + 2, 18, 18}
	if clicked {
		*v = !*v
	}
	if *v {
		u.fill(box, 4, u.link)
		u.icon("check", box, u.field)
	} else {
		u.fill(box, 4, u.field)
		u.stroke(box.inset(.75), 3.5, 1.5, u.muted)
	}
	for i, l := range lines {
		u.text(l, x+28, y+float64(i)*styleText.lineHeight(), styleText, u.ink)
	}
	u.ring(id, box, 4)
	return h, clicked
}

func (u *ui) slider(id string, r rect, v *int, lo, hi int) (changed bool) {
	if u.enabled {
		u.focusIDs = append(u.focusIDs, id)
	}
	if u.over(r) {
		u.cursor = ebiten.CursorShapePointer
		if u.in.pressed {
			u.active, u.focus = id, id
		}
	}
	old := *v
	if u.active == id && u.in.down {
		t := min(max((u.in.x-r.x-9)/(r.w-18), 0), 1)
		*v = lo + int(math.Round(t*float64(hi-lo)))
	}
	if u.focus == id && u.enabled {
		if u.key(ebiten.KeyArrowLeft) || u.key(ebiten.KeyArrowDown) {
			*v = max(lo, *v-1)
		}
		if u.key(ebiten.KeyArrowRight) || u.key(ebiten.KeyArrowUp) {
			*v = min(hi, *v+1)
		}
	}
	t := float64(*v-lo) / float64(hi-lo)
	mid := r.y + r.h/2
	knob := rect{r.x + t*(r.w-18), mid - 9, 18, 18}
	u.fill(rect{r.x, mid - 3, r.w, 6}, 3, u.line)
	u.fill(rect{r.x, mid - 3, knob.x - r.x + 9, 6}, 3, u.link)
	u.fill(knob, 9, u.link)
	u.ring(id, knob, 9)
	return *v != old
}

type choice struct {
	label string
	value string
}

// choose is a drop-down list.
func (u *ui) choose(id string, r rect, v *string, list []choice, set func(string)) {
	hover, clicked := u.click(id, r, true)
	line := u.line
	if hover {
		line = u.muted
	}
	u.fill(r, 9, u.field)
	u.stroke(r.inset(.75), 8.25, 1.5, line)
	label := *v
	for _, c := range list {
		if c.value == *v {
			label = c.label
		}
	}
	u.textIn(label, rect{r.x + 12, r.y, r.w - 42, r.h}, styleText, u.ink)
	u.icon("down", rect{r.x + r.w - 28, r.y + r.h/2 - 8, 16, 16}, u.muted)
	u.ring(id, r, 9)
	if clicked {
		var items []menuItem
		for _, c := range list {
			items = append(items, menuItem{label: c.label, checked: c.value == *v, do: func() { set(c.value) }})
		}
		u.menu(id, r.x, r.y+r.h+4, r.w, items)
	}
}

type menuItem struct {
	label, hint, icon string
	checked           bool
	line              bool // a line above
	note              bool // cannot be chosen
	do                func()
}

// menu opens a menu over everything else.
func (u *ui) menu(id string, x, y, minW float64, items []menuItem) {
	if u.popupID == id && u.popup != nil {
		u.popup = nil
		return
	}
	const rowH = 34
	w, h, checks := minW, 12.0, false
	for _, it := range items {
		checks = checks || it.checked
	}
	for _, it := range items {
		iw := measure(it.label, styleBtn) + 28
		if it.hint != "" {
			iw += measure(it.hint, styleSmall) + 28
		}
		if checks {
			iw += 24
		}
		w = max(w, iw+12)
		h += rowH
		if it.line {
			h += 9
		}
	}
	u.popupID, u.popupNew = id, true
	u.popup = func() {
		w, h := min(w, u.w-16), min(h, u.h-16)
		box := rect{min(max(x, 8), u.w-w-8), y, w, h}
		if box.y+h > u.h-8 {
			box.y = max(8, u.h-8-h)
		}
		u.shadow(box, 11)
		u.fill(box, 11, u.panel)
		u.stroke(box.inset(.5), 10.5, 1, u.line)
		closing := ((u.in.pressed || u.in.menu) && !box.has(u.in.x, u.in.y) || u.key(ebiten.KeyEscape)) && !u.popupNew
		u.scrollArea("menu:"+id, box.inset(6), func(r rect) float64 {
			at := r.y
			for i, it := range items {
				if it.line {
					u.fill(rect{r.x + 6, at + 4, r.w - 12, 1}, 0, u.line)
					at += 9
				}
				row := rect{r.x, at, r.w, rowH}
				iid := id + ":" + it.label + string(rune('0'+i%10))
				hover, clicked := u.click(iid, row, !it.note)
				if hover {
					u.fill(row, 7, alpha(u.ink, .09))
				}
				if it.note {
					u.textIn(it.label, rect{row.x + 12, at, r.w, rowH}, styleSmall, u.muted)
					at += rowH
					continue
				}
				lx := row.x + 12
				if checks {
					if it.checked {
						u.icon("check", rect{lx - 2, at + rowH/2 - 8, 16, 16}, u.link)
					}
					lx += 24
				}
				u.textIn(it.label, rect{lx, at, r.w, rowH}, styleBtn, u.ink)
				if it.hint != "" {
					hw := measure(it.hint, styleSmall)
					u.textIn(it.hint, rect{row.x + row.w - 12 - hw, at, hw + 1, rowH}, styleSmall, u.muted)
				}
				u.ring(iid, row, 7)
				if clicked && !closing {
					closing = true
					it.do()
				}
				at += rowH
			}
			return at - r.y
		})
		if closing && u.popupID == id {
			u.popup = nil
		}
	}
}

// shadow under something that lies on top.
func (u *ui) shadow(r rect, radius float64) {
	for i := 1.0; i <= 5; i++ {
		u.fill(rect{r.x - i*2, r.y - i*2 + 5, r.w + i*4, r.h + i*4}, radius+i*2, color.NRGBA{4, 18, 24, 15})
	}
}

// scroll areas keep their position by id.
type scroll struct {
	at, height float64
	grab       float64
}

// scrollArea shows content that may be higher than r: draw gets the area to
// draw in, moved, and returns the height it needed.
func (u *ui) scrollArea(id string, r rect, draw func(rect) float64) {
	s := u.scrolls[id]
	if s == nil {
		s = &scroll{}
		u.scrolls[id] = s
	}
	if u.over(r) && u.in.wheel != 0 && s.height > r.h {
		s.at -= u.in.wheel * 48
		u.in.wheel = 0
	}
	most := max(0, s.height-r.h)
	bar := rect{r.x + r.w - 7, r.y, 7, r.h}
	if most > 0 {
		knobH := max(28, r.h*r.h/s.height)
		travel := r.h - knobH
		knob := rect{bar.x + 1, r.y + s.at/most*travel, 5, knobH}
		if u.over(rect{bar.x - 4, bar.y, 14, bar.h}) && u.in.pressed {
			u.active = id
			if s.grab = u.in.y - knob.y; s.grab < 0 || s.grab > knobH {
				s.grab = knobH / 2
			}
		}
		if u.active == id && u.in.down {
			s.at = (u.in.y - s.grab - r.y) / travel * most
		}
	}
	s.at = min(max(s.at, 0), most)
	u.within(r, func() { s.height = draw(rect{r.x, r.y - s.at, r.w, r.h}) })
	if most > 0 {
		knobH := max(28, r.h*r.h/s.height)
		u.fill(rect{bar.x + 1, r.y + s.at/most*(r.h-knobH), 5, knobH}, 2.5, alpha(u.ink, .32))
	}
}

// field is a line of text being edited.
type field struct {
	in    textinput.Field
	seen  bool
	off   float64 // scrolled to the left by this much
	since time.Time
	drag  int
}

type fieldOpts struct {
	placeholder string
	style       style
	digits      int // only digits, at most this many
	center      bool
	secret      bool // shows dots
}

// seen is how text looks in the field.
func (o fieldOpts) seen(s string) string {
	if o.secret {
		return strings.Repeat("•", utf8.RuneCountInString(s))
	}
	return s
}

// indexAt finds the place in s that is nearest to x.
func (o fieldOpts) indexAt(s string, x float64) int {
	i := indexAt(o.seen(s), x, o.style)
	if o.secret {
		n := i / len("•")
		for i = 0; n > 0; n-- {
			_, l := utf8.DecodeRuneInString(s[i:])
			i += l
		}
	}
	return i
}

// edit is a text field; it returns whether Enter was pressed in it.
func (u *ui) edit(id string, r rect, v *string, o fieldOpts) (entered bool) {
	f := u.fields[id]
	if f == nil {
		f = &field{}
		f.in.SetTextAndSelection(*v, len(*v), len(*v))
		u.fields[id] = f
	}
	f.seen = true
	if o.style.size == 0 {
		o.style = styleText
	}
	if f.in.Text() != *v {
		f.in.SetTextAndSelection(*v, len(*v), len(*v))
	}
	if u.enabled {
		u.focusIDs = append(u.focusIDs, id)
	}
	inner := rect{r.x + 12, r.y, r.w - 24, r.h}
	shown := f.in.TextForRendering()
	x0 := inner.x - f.off
	if o.center {
		x0 = inner.x + (inner.w-measure(o.seen(shown), o.style))/2
	}
	if u.over(r) {
		u.cursor = ebiten.CursorShapeText
		if u.in.pressed {
			u.active, u.focus = id, id
			f.drag = o.indexAt(f.in.Text(), u.in.x-x0)
			f.in.SetSelection(f.drag, f.drag)
			f.since = u.now
		}
	}
	focused := u.focus == id && u.enabled
	if focused {
		if !f.in.IsFocused() {
			f.in.Focus()
			f.since = u.now
			if u.byKeys {
				f.in.SetSelection(0, len(f.in.Text()))
			}
		}
		if u.active == id && u.in.down && !u.in.pressed {
			a, b := f.drag, o.indexAt(f.in.Text(), u.in.x-x0)
			f.in.SetSelection(min(a, b), max(a, b))
		}
		entered = u.typing(f, r, x0, o)
	} else if f.in.IsFocused() {
		f.in.Blur()
	}
	*v = f.in.Text()

	u.fill(r, 9, u.field)
	line := u.line
	if focused {
		line = u.link
	}
	u.stroke(r.inset(.75), 8.25, 1.5, line)
	shown = f.in.TextForRendering()
	if o.center {
		x0 = inner.x + (inner.w-measure(o.seen(shown), o.style))/2
	}
	u.within(rect{r.x + 6, r.y, r.w - 12, r.h}, func() {
		if shown == "" && o.placeholder != "" {
			u.textIn(o.placeholder, inner, o.style, alpha(u.muted, .8))
		}
		a, b := f.in.Selection()
		caret := b
		if n := f.in.UncommittedTextLengthInBytes(); n > 0 { // the input method is at work
			cs, _, _ := f.in.CompositionSelection()
			ux, uw := x0+measure(o.seen(shown[:a]), o.style), measure(o.seen(shown[a:a+n]), o.style)
			u.fill(rect{ux, r.y + r.h/2 + o.style.size*.62, uw, 1.5}, 0, u.link)
			caret = a + cs
		} else if focused && a != b {
			sx := x0 + measure(o.seen(shown[:a]), o.style)
			u.fill(rect{sx, r.y + r.h/2 - o.style.size*.7, measure(o.seen(shown[a:b]), o.style), o.style.size * 1.4}, 3, alpha(u.link, .3))
		}
		cx := measure(o.seen(shown[:min(caret, len(shown))]), o.style)
		if !o.center {
			f.off = min(f.off, max(0, measure(o.seen(shown), o.style)+4-inner.w))
			f.off = min(max(f.off, cx-inner.w+2), max(cx, 0))
			x0 = inner.x - f.off
		}
		u.text(o.seen(shown), x0, r.y+(r.h-o.style.lineHeight())/2, o.style, u.ink)
		if focused && u.now.Sub(f.since)%time.Second < 550*time.Millisecond {
			u.fill(rect{x0 + cx - .5, r.y + r.h/2 - o.style.size*.62, 1.5, o.style.size * 1.24}, 0, u.ink)
		}
		u.busy = u.busy || focused
	})
	return entered
}

func (u *ui) typing(f *field, r rect, x0 float64, o fieldOpts) (entered bool) {
	a, b := f.in.Selection()
	text := f.in.Text()
	caret := caretBounds(rect{x0 + measure(o.seen(text[:a]), o.style), r.y + r.h/2 - o.style.size*.7, 1, o.style.size * 1.4})
	handled, err := f.in.HandleInputWithBounds(caret)
	if o.digits > 0 {
		t := strings.Map(func(r rune) rune {
			if r >= '０' && r <= '９' {
				r -= '０' - '0'
			}
			if r < '0' || r > '9' {
				return -1
			}
			return r
		}, f.in.Text())
		if t = t[:min(len(t), o.digits)]; t != f.in.Text() {
			f.in.SetTextAndSelection(t, len(t), len(t))
		}
	} else if t := f.in.Text(); strings.ContainsAny(t, "\r\n") {
		t = strings.NewReplacer("\r", "", "\n", "").Replace(t)
		f.in.SetTextAndSelection(t, len(t), len(t))
	}
	if handled || err != nil {
		f.since = u.now
		return false
	}
	text = f.in.Text()
	a, b = f.in.Selection()
	put := func(s string) {
		f.in.SetTextAndSelection(text[:a]+s+text[b:], a+len(s), a+len(s))
		text = f.in.Text()
		a, b = a+len(s), a+len(s)
	}
	move := func(to int) {
		if u.in.shift { // grow or shrink the selection
			if to < a || a == b && to < b {
				a = to
			} else {
				b = to
			}
			f.in.SetSelection(min(a, b), max(a, b))
			return
		}
		f.in.SetSelection(to, to)
		a, b = to, to
	}
	for _, k := range slices.Clone(u.in.keys) {
		f.since = u.now
		take := true
		switch {
		case u.in.ctrl && k == ebiten.KeyA:
			f.in.SetSelection(0, len(text))
			a, b = 0, len(text)
		case u.in.ctrl && (k == ebiten.KeyC || k == ebiten.KeyX):
			if a != b && u.writeClipboard != nil {
				u.writeClipboard(text[a:b])
				if k == ebiten.KeyX {
					put("")
				}
			}
		case u.in.ctrl && k == ebiten.KeyV:
			if u.readClipboard != nil {
				put(strings.Trim(u.readClipboard(), "\r\n\t "))
			}
		case k == ebiten.KeyBackspace:
			if a == b {
				a = prevRune(text, a)
			}
			put("")
		case k == ebiten.KeyDelete:
			if a == b {
				b = nextRune(text, b)
			}
			put("")
		case k == ebiten.KeyArrowLeft:
			if a != b && !u.in.shift {
				move(a)
			} else {
				move(prevRune(text, a))
			}
		case k == ebiten.KeyArrowRight:
			if a != b && !u.in.shift {
				move(b)
			} else {
				move(nextRune(text, b))
			}
		case k == ebiten.KeyHome || k == ebiten.KeyArrowUp:
			move(0)
		case k == ebiten.KeyEnd || k == ebiten.KeyArrowDown:
			move(len(text))
		case k == ebiten.KeyEnter || k == ebiten.KeyNumpadEnter:
			entered = true
		default:
			take = false
		}
		if take {
			u.key(k)
		}
	}
	return entered
}

// readInput collects what happened since the last frame.
func (u *ui) readInput(scale float64) input {
	x, y := ebiten.CursorPositionF()
	_, wy := ebiten.Wheel()
	in := input{
		x: x / scale, y: y / scale, wheel: wy,
		pressed:  inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft),
		released: inpututil.IsMouseButtonJustReleased(ebiten.MouseButtonLeft),
		down:     ebiten.IsMouseButtonPressed(ebiten.MouseButtonLeft),
		menu:     inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonRight),
		shift:    ebiten.IsKeyPressed(ebiten.KeyShift),
		ctrl:     ebiten.IsKeyPressed(ebiten.KeyControl),
	}
	if u.mac {
		in.ctrl = ebiten.IsKeyPressed(ebiten.KeyMeta)
	}
	for _, k := range inpututil.AppendPressedKeys(nil) {
		// Repeat like the system does.
		if d := inpututil.KeyPressDuration(k); d == 1 || d > 28 && d%2 == 0 {
			in.keys = append(in.keys, k)
		}
	}
	return in
}
