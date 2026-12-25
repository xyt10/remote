//go:build windows || darwin || desktop

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/stream"
)

type nrgba = color.NRGBA

// panel draws the box of a dialog and what it covers.
func panel(u *ui, w, h float64) rect {
	u.fill(rect{0, 0, u.w, u.h}, 0, nrgba{R: 8, G: 26, B: 32, A: 158})
	w, h = min(w, u.w-32), min(h, u.h-32)
	r := rect{(u.w - w) / 2, (u.h - h) / 2, w, h}
	u.shadow(r, 15)
	u.fill(r, 15, u.panel)
	return r
}

// askDialog asks a question, or says something.
type askDialog struct {
	title, text, ok string
	cancel, input   bool
	secret          bool // hide what is typed
	least           int  // characters
	value           string
	do              func()
	with            func(string)
	started         bool
}

func (d *askDialog) draw(a *app, u *ui) bool {
	const w = 460
	tw := min(w, u.w-32) - 56
	h := 26 + 30 + 26 + btnHeight + 22
	if d.text != "" {
		h += 8 + int(float64(len(wrap(d.text, tw, styleText)))*styleText.lineHeight())
	}
	if d.input {
		h += 54
	}
	tl := wrap(d.title, tw, styleH3)
	h += (len(tl) - 1) * int(styleH3.lineHeight())
	r := panel(u, w, float64(h))
	if !d.started {
		d.started = true
		u.focus, u.byKeys = "ask.ok", false
		if d.input {
			u.focus = "ask.input"
		}
	}
	x, y := r.x+28, r.y+26
	y += u.para(d.title, x, y, tw, styleH3, u.ink)
	if d.text != "" {
		y += 8 + u.para(d.text, x, y+8, tw, styleText, u.muted)
	}
	done := false
	if d.input {
		done = u.edit("ask.input", rect{x, y + 12, tw, 42}, &d.value, fieldOpts{secret: d.secret})
		y += 54
	}
	y = r.y + r.h - 26 - btnHeight + 2
	bw := u.buttonWidth(d.ok, buttonOpts{kind: btnPrimary})
	bx := r.x + r.w - 28 - bw
	short := utf8.RuneCountInString(strings.TrimSpace(d.value)) < d.least
	if _, ok := u.button("ask.ok", d.ok, bx, y, buttonOpts{kind: btnPrimary, disabled: short}); ok {
		done = true
	}
	done = done && !short
	quit := u.key(ebiten.KeyEscape)
	if d.cancel || d.input {
		cw := u.buttonWidth("取消", buttonOpts{})
		if _, ok := u.button("ask.cancel", "取消", bx-10-cw, y, buttonOpts{}); ok {
			quit = true
		}
	}
	if done && d.do != nil {
		d.do()
	}
	if done && d.with != nil {
		d.with(d.value)
	}
	return !done && !quit
}

// pinDialog asks for the PIN on the host's screen, or for its password.
type pinDialog struct {
	v        *view
	password bool
	pin      string // or the password
	err      string
	info     bool // err is no error
	waiting  bool
	started  bool
}

func (d *pinDialog) draw(a *app, u *ui) bool {
	name := a.title(d.v.name)
	head, text, other := "输入 "+name+" 屏幕上的 PIN", "那台电脑上会弹出 4 位数字，在它的 Remote 窗口里也能看到。只有第一次连接要输入。", "改用访问密码"
	if d.password {
		head, text, other = "输入 "+name+" 的访问密码", "在那台电脑的 Remote 窗口里设置的密码。只有第一次连接要输入。", "改用 PIN"
	}
	tw := min(460, u.w-32) - 56
	title := wrap(head, tw, styleH3)
	body := wrap(text, tw, styleText)
	h := 26 + float64(len(title))*styleH3.lineHeight() + 8 + float64(len(body))*styleText.lineHeight() + 16 + 64 + 60 + btnHeight + 24
	r := panel(u, 460, h)
	if !d.started {
		d.started = true
		u.focus = "pin"
	}
	x, y := r.x+28, r.y+26
	y += u.para(head, x, y, tw, styleH3, u.ink) + 8
	y += u.para(text, x, y, tw, styleText, u.muted) + 16
	old, enter := d.pin, false
	if d.password {
		enter = u.edit("pin", rect{x, y + 10, tw, 42}, &d.pin, fieldOpts{secret: true})
	} else {
		enter = u.edit("pin", rect{x, y, tw, 64}, &d.pin, fieldOpts{digits: 4, center: true, style: style{size: 34, weight: 650, stretch: 112, spacing: .3}})
	}
	full := d.password && d.pin != "" || len(d.pin) == 4
	if d.pin != old {
		enter = enter || !d.password && full
		if d.pin != "" {
			d.err = ""
		}
	}
	y += 64 + 8
	col := u.bad
	if d.info {
		col = u.muted
	}
	u.para(d.err, x, y, tw, styleSmall, col)
	y = r.y + r.h - 24 - btnHeight
	if d.password || d.v.features[stream.FeaturePassword] {
		if _, ok := u.linkText("pin.other", other, x, y+8, styleText); ok {
			d.password, d.pin, d.err = !d.password, "", ""
			u.focus = "pin"
		}
	} else if _, ok := u.linkText("pin.new", "换一个 PIN", x, y+8, styleText); ok {
		d.v.newPIN()
		d.err, d.info = "新的 PIN 已显示在主机屏幕上。30 秒内重复请求，看到的是同一个。", true
		u.focus = "pin"
	}
	bw := u.buttonWidth("配对", buttonOpts{kind: btnPrimary})
	bx := r.x + r.w - 28 - bw
	_, ok := u.button("pin.ok", "配对", bx, y, buttonOpts{kind: btnPrimary, disabled: !full || d.waiting})
	if (ok || enter) && full && !d.waiting {
		d.waiting, d.err, d.info = true, "", false
		if s := d.v.sess; s != nil && d.password {
			s.Password(d.pin)
		} else if s != nil {
			s.PIN(d.pin)
		}
	}
	cw := u.buttonWidth("取消", buttonOpts{})
	_, quit := u.button("pin.cancel", "取消", bx-10-cw, y, buttonOpts{})
	if quit || u.key(ebiten.KeyEscape) {
		a.quit(d.v)
		return false
	}
	return true
}

func (d *pinDialog) failed(msg string) {
	d.waiting, d.info, d.err, d.pin = false, false, msg, ""
	d.v.a.u.focus = "pin"
}

// settingsDialog has everything that can be chosen.
type settingsDialog struct{}

var (
	resolutions = []choice{{"和主机一样", "0x0"}, {"3840 × 2160", "3840x2160"}, {"2560 × 1440", "2560x1440"}, {"1920 × 1080", "1920x1080"}, {"1280 × 720", "1280x720"}}
	frameRates  = []choice{{"30 帧/秒", "30"}, {"60 帧/秒", "60"}, {"90 帧/秒", "90"}, {"120 帧/秒", "120"}, {"144 帧/秒", "144"}}
	codecs      = []choice{{"H.264（推荐）", "h264"}, {"JPEG（兼容模式）", "jpeg"}}
)

func (d *settingsDialog) draw(a *app, u *ui) bool {
	r := panel(u, 640, 560)
	open := true
	title := rect{r.x + 28, r.y + 20, r.w - 56, 38}
	u.textIn("设置", title, styleH2, u.ink)
	if u.buttonIn("settings.close", "", rect{r.x + r.w - 58, title.y, btnHeight, btnHeight}, buttonOpts{kind: btnQuiet, icon: "close"}) || u.key(ebiten.KeyEscape) {
		open = false
	}
	before := a.set
	u.scrollArea("settings", rect{r.x, r.y + 66, r.w, r.h - 76}, func(c rect) float64 {
		x, y, w := c.x+28, c.y+4, c.w-56
		u.text("画面和声音", x, y, styleBold, u.ink)
		y += 30
		half := (w - 22) / 2
		field := func(id, label string, fx, fy float64, v *string, list []choice) {
			u.text(label, fx, fy, styleSmall, u.muted)
			u.choose(id, rect{fx, fy + 24, half, 42}, v, list, func(s string) { *v = s; a.settingsChanged() })
		}
		field("res", "分辨率", x, y, &a.set.Res, resolutions)
		field("fps", "帧率", x+half+22, y, &a.set.FPS, frameRates)
		y += 82
		field("codec", "编码", x, y, &a.set.Codec, codecs)
		label := "最高码率"
		u.text(label, x+half+22, y, styleSmall, u.muted)
		val := strconv.Itoa(a.set.Bitrate) + " Mbps"
		u.text(val, x+w-measure(val, styleSmall), y, styleSmall, u.ink)
		u.slider("bitrate", rect{x + half + 22, y + 24, half, 42}, &a.set.Bitrate, 2, 150)
		y += 86
		ch, _ := u.check("audio", "播放主机的声音", x, y, half, &a.set.Audio)
		u.check("relmouse", "游戏鼠标（锁定指针）", x+half+22, y, half, &a.set.RelMouse)
		y += ch + 14
		adapt := !a.set.Fixed
		ch, _ = u.check("adapt", "网络不好时自动降低码率", x, y, half, &adapt)
		a.set.Fixed = !adapt
		y += ch + 30

		u.text("对方的电脑", x, y, styleBold, u.ink)
		y += 30
		ch, _ = u.check("lockend", "断开后锁定它的屏幕", x, y, half, &a.set.LockEnd)
		c2, _ := u.check("privacy", "连接后让它的显示器变黑（隐私屏，Windows 和 Mac）", x+half+22, y, half, &a.set.Privacy)
		y += max(ch, c2) + 30

		u.text("连接后的快捷键", x, y, styleBold, u.ink)
		y += 28
		y += u.para("按住 Ctrl Alt Shift，再按：", x, y, w, styleText, u.muted) + 8
		kx := x
		for _, k := range [][2]string{{"Q", "断开"}, {"X", "全屏"}, {"M", "切换鼠标"}, {"S", "统计"}} {
			u.fill(rect{kx, y, 26, 24}, 6, u.field)
			u.stroke(rect{kx + .75, y + .75, 24.5, 22.5}, 5.5, 1.5, u.line)
			u.text(k[0], kx+13-measure(k[0], styleSmall)/2, y+2, styleSmall, u.ink)
			kx += 34 + u.text(k[1], kx+34, y+1, styleText, u.muted) + 22
		}
		y += 24 + 30

		u.text("网络", x, y, styleBold, u.ink)
		y += 28
		tw := u.text("已加入 ", x, y, styleText, u.muted)
		tw += u.textIn(a.state.Control, rect{x + tw, y, w - tw - 100, styleText.lineHeight()}, styleMono, u.ink)
		if _, ok := u.linkText("change", "换一个网络", x+tw+14, y, styleText); ok {
			open = false
			a.changeNetwork()
		}
		y += 40
		tw = u.text("Remote "+strings.TrimPrefix(a.o.Version, "v")+"  ", x, y, styleSmall, u.muted)
		if a.update != "" {
			tw += u.text(a.update+"  ", x+tw, y, styleSmall, u.muted)
			if strings.HasPrefix(a.update, "有新版本") {
				if _, ok := u.linkText("download", "打开下载页", x+tw, y, styleSmall); ok {
					a.o.OpenURL(releasesPage)
				}
			}
		} else if _, ok := u.linkText("update", "检查更新", x+tw, y, styleSmall); ok {
			a.checkUpdate()
		}
		return y + 30 - c.y
	})
	if fmt.Sprint(before) != fmt.Sprint(a.set) {
		a.settingsChanged()
	}
	return open
}

const releasesPage = "https://github.com/xyt10/remote/releases/latest"

// checkUpdate asks GitHub for the newest version; only when told to.
func (a *app) checkUpdate() {
	a.update = "正在检查…"
	go func() {
		say := ""
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/xyt10/remote/releases/latest", nil)
		req.Header.Set("Accept", "application/vnd.github+json")
		var rel struct {
			Tag string `json:"tag_name"`
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&rel)
			resp.Body.Close()
		}
		switch {
		case err != nil || rel.Tag == "":
			say = "没能检查更新，请稍后再试"
		case newer(rel.Tag, a.o.Version):
			say = "有新版本 " + strings.TrimPrefix(rel.Tag, "v")
		default:
			say = "已经是最新版"
		}
		a.post(func() { a.update = say })
	}()
}

// newer compares versions such as v0.10.2; ours may be a development build.
func newer(theirs, ours string) bool {
	num := func(s string) (n [3]int) {
		fmt.Sscanf(strings.TrimPrefix(s, "v"), "%d.%d.%d", &n[0], &n[1], &n[2])
		return n
	}
	t, o := num(theirs), num(ours)
	return slices.Compare(t[:], o[:]) > 0
}

// settingsChanged keeps the settings and has the open streams use them.
func (a *app) settingsChanged() {
	a.saveSettings()
	for _, v := range a.views {
		v.settingsAt = a.u.now
	}
}
