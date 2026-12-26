//go:build windows || darwin || desktop

package app

import (
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/decode"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// view shows the screen of one computer.
type view struct {
	a        *app
	name     string // of the host
	key, os  string
	sess     *client.Session
	features map[string]bool
	displays []stream.Display
	display  int
	used     stream.VideoParams // what the stream was started with

	status, notice string
	lastErr        string
	gone           bool // asked to end
	streamed       bool // this session has shown a picture
	pictured       bool // any session has
	retryUntil     time.Time
	retryAt        time.Time
	settingsAt     time.Time

	pic     pictures
	screen  screenImage
	sound   *player
	stats   client.Stats
	shown   int // pictures painted since the last statistics
	fps     int
	show    bool // the statistics
	input   forwarder
	barTill time.Time
	barAt   float64 // 0 hidden, 1 shown
	lockEnd bool
	private bool // the host's screen is black
	adapt   adapter

	clip viewClipboard
}

func (a *app) viewOf(name string) *view {
	for _, v := range a.views {
		if v.name == name {
			return v
		}
	}
	return nil
}

// open shows a computer, connecting to it if necessary.
func (a *app) open(p coord.Node) {
	v := a.viewOf(p.Name)
	if v == nil {
		v = &view{a: a, name: p.Name, key: p.Key.String(), os: p.OS, display: a.set.Displays[p.Name]}
		v.input.v = v
		v.input.rel = a.set.RelMouse
		a.views = append(a.views, v)
		v.connect()
	}
	a.show(v)
}

func (a *app) show(v *view) {
	if a.cur == v {
		return
	}
	if a.cur != nil {
		a.cur.input.release()
	}
	a.cur, a.repaint = v, true
	a.u.focus = ""
	if v == nil {
		ebiten.SetCursorMode(ebiten.CursorModeVisible)
		ebiten.SetWindowTitle("Remote")
		if ebiten.IsFullscreen() {
			ebiten.SetFullscreen(false)
		}
		return
	}
	v.barTill = time.Now().Add(3 * time.Second)
	ebiten.SetWindowTitle(a.title(v.name) + " - Remote")
}

// quit ends a view.
func (a *app) quit(v *view) {
	v.gone = true
	v.close()
	for i, x := range a.views {
		if x == v {
			a.views = append(a.views[:i], a.views[i+1:]...)
			break
		}
	}
	if a.cur == v {
		a.show(nil)
	}
}

func (v *view) close() {
	v.input.release()
	if s := v.sess; s != nil {
		v.sess = nil
		go s.Close()
	}
	if v.sound != nil {
		v.sound.close()
		v.sound = nil
	}
	v.pic.close()
	v.clip.end()
}

// connect starts a session.
func (v *view) connect() {
	v.lastErr, v.notice, v.streamed, v.retryAt = "", "", false, time.Time{}
	v.status = "正在连接 " + v.a.title(v.name) + "…"
	v.used, v.lockEnd = v.want(), v.a.set.LockEnd
	v.pic.start(v)
	if v.a.set.Audio {
		v.sound = newPlayer(v.a.o.Logf)
	}
	sound := v.sound
	var s *client.Session
	ready := make(chan struct{})
	s = v.a.cl.Open(v.a.ctx, client.Options{Host: v.key, Video: v.used, Audio: v.a.set.Audio, Display: v.display, LockEnd: v.a.set.LockEnd, ClipData: host.Rich(v.a.clip) != nil}, client.Handler{
		Event: func(e client.Event) {
			<-ready
			v.a.post(func() {
				if v.sess == s {
					v.event(e)
				}
			})
		},
		Frame: v.pic.push,
		PCM:   func(_ int64, pcm []float32) { sound.push(pcm) },
	})
	v.sess = s
	close(ready)
	go func() {
		<-s.Done()
		v.a.post(func() {
			if v.sess == s {
				v.ended()
			}
		})
	}()
}

// want is how the stream should be now.
func (v *view) want() stream.VideoParams {
	p := v.a.set.video()
	p.Codec = v.a.codecs()
	if k := v.adapt.kbps; k > 0 && !v.a.set.Fixed {
		p.BitrateKbps = min(p.BitrateKbps, k)
	}
	return p
}

// applyVideo passes changed settings on to the hosts.
func (a *app) applyVideo() {
	for _, v := range a.views {
		v.apply()
	}
}

func (v *view) apply() {
	if now := v.want(); now != v.used && v.sess != nil {
		v.used = now
		v.sess.SetVideo(now)
	}
}

func (v *view) event(e client.Event) {
	switch e.Kind {
	case client.EventHello:
		v.features = map[string]bool{}
		for _, f := range e.Hello.Features {
			v.features[f] = true
		}
		v.displays = e.Hello.Displays
		if e.Hello.Paired {
			v.status = "正在启动串流…"
		} else {
			v.status = ""
		}
		v.clip.reset()
	case client.EventPairNeeded:
		v.a.dialog = &pinDialog{v: v, password: v.features[stream.FeaturePassword]}
	case client.EventPairFailed:
		if d, ok := v.a.dialog.(*pinDialog); ok && d.v == v {
			d.failed(explain(e.Error))
		}
	case client.EventPaired:
		v.closePIN()
		v.status = "配对成功，正在启动串流…"
	case client.EventStarted:
		v.status = "等待画面…"
		if v.a.set.Last == nil {
			v.a.set.Last = map[string]time.Time{}
		}
		v.a.set.Last[v.name] = time.Now()
		v.a.saveSettings()
		if (v.private || v.a.set.Privacy) && v.features[stream.FeaturePrivacy] {
			v.setPrivacy(true)
		}
	case client.EventStats:
		v.stats = e.Stats
		v.fps, v.shown = v.shown, 0
		if v.streamed && v.adapt.second(v.stats, v.a.set.Bitrate*1000, time.Now()) {
			v.apply()
		}
	case client.EventClipboard:
		if e.Clip != nil {
			v.gotClip(e.Clip)
		} else {
			v.gotClipboard(e.Text)
		}
	case client.EventNotice:
		if e.Notice == stream.NoticeFailed {
			v.a.toast("没有做成："+explain(e.Text), 6*time.Second)
			break
		}
		v.setNotice(e.Notice)
	case client.EventError:
		v.lastErr = e.Error
		v.status = explain(e.Error)
	}
}

func (v *view) closePIN() {
	if d, ok := v.a.dialog.(*pinDialog); ok && d.v == v {
		v.a.dialog = nil
	}
}

func (v *view) newPIN() {
	if v.sess != nil {
		v.sess.NewPIN()
	}
}

// ended decides what happens when a session is over. One that broke off
// (the network changed, the host restarted or another user took over its
// screen) is picked up again for two minutes; the last picture stays up.
func (v *view) ended() {
	v.closePIN()
	reason := v.lastErr
	v.close()
	if v.gone {
		return
	}
	now := time.Now()
	lost := reason == "" || strings.HasPrefix(reason, "connection to host lost")
	if v.streamed && lost {
		v.retryUntil = now.Add(2 * time.Minute)
	}
	if now.Before(v.retryUntil) && (lost || regexp.MustCompile(`^(cannot reach host|unknown host|bad hello)`).MatchString(reason)) {
		v.status = "连接断开，正在重新连接…"
		v.retryAt = now.Add(2 * time.Second)
		if v.streamed {
			v.retryAt = now.Add(500 * time.Millisecond)
		}
		return
	}
	v.a.quit(v)
	if reason == "" {
		reason = "connection to host lost"
	}
	v.a.dialog = &askDialog{title: "和 " + v.a.title(v.name) + " 的连接结束了", text: explain(reason), ok: "知道了"}
}

// setNotice says why the picture stands still.
func (v *view) setNotice(code string) {
	switch code {
	case "input_permission":
		v.a.toast("主机还没有“辅助功能”权限，键盘和鼠标不起作用。请在那台 Mac 的 系统设置 → 隐私与安全性 → 辅助功能 里打开 Remote。", 12*time.Second)
	case "secure_desktop":
		v.notice = "主机正显示锁屏、登录界面或管理员确认框，现在的运行方式看不到它。\n在主机上处理完会自动恢复；想远程也能操作，请在主机的 Remote 里点“安装”，装成系统服务。"
	case "screen_permission":
		v.notice = "主机还没有“屏幕录制”权限，看不到画面。\n请在那台 Mac 的 系统设置 → 隐私与安全性 → 屏幕录制（录屏与系统录音）里打开 Remote，打开后会自动恢复。"
	default:
		v.notice = ""
	}
}

// ---- the page ----

func (v *view) draw(u *ui, overlay bool) {
	if !v.retryAt.IsZero() && u.now.After(v.retryAt) {
		v.connect()
	}
	if !v.settingsAt.IsZero() && u.now.Sub(v.settingsAt) > 600*time.Millisecond {
		v.settingsAt = time.Time{}
		v.adapt = adapter{}
		if v.sess != nil && v.lockEnd != v.a.set.LockEnd {
			v.lockEnd = v.a.set.LockEnd
			v.sess.SetLockEnd(v.lockEnd)
		}
		v.apply()
	}
	if v.pic.fetch(&v.screen) {
		v.shown++
		if !v.streamed {
			v.streamed, v.pictured, v.retryUntil = true, true, time.Time{}
		}
		if v.sess != nil {
			v.status = ""
		}
	}
	all := rect{0, 0, u.w, u.h}
	u.fill(all, 0, nrgba{R: 0, G: 0, B: 0, A: 255})
	box := fit(all, v.screen.w, v.screen.h)
	if v.screen.w > 0 {
		u.add(op{kind: opVideo, r: box, n: v.screen.n})
	}
	bar := v.bar(u, overlay)
	if v.status != "" {
		v.message(u, v.status, u.h/2-24, styleText)
	}
	if v.notice != "" {
		v.message(u, v.notice, u.h/2+40, styleText)
	}
	if v.show {
		v.statistics(u)
	}
	busy := overlay || bar.has(u.in.x, u.in.y) || u.popup != nil || v.a.dialog != nil
	v.input.run(u, box, busy)
	v.syncClipboard(u.now)
	v.a.dropped(v.ref(), v.features[stream.FeatureFiles])
}

func (v *view) ref() hostRef { return hostRef{v.key, v.name} }

func fit(all rect, w, h int) rect {
	if w <= 0 || h <= 0 {
		return all
	}
	s := min(all.w/float64(w), all.h/float64(h))
	bw, bh := float64(w)*s, float64(h)*s
	return rect{all.x + (all.w-bw)/2, all.y + (all.h-bh)/2, bw, bh}
}

func (v *view) message(u *ui, s string, y float64, st style) {
	lines := wrap(s, min(620, u.w-100), st)
	w := 0.0
	for _, l := range lines {
		w = max(w, measure(l, st))
	}
	h := float64(len(lines)) * st.lineHeight()
	r := rect{(u.w - w - 44) / 2, y, w + 44, h + 24}
	u.fill(r, 11, nrgba{R: 0x17, G: 0x35, B: 0x3e, A: 235})
	for i, l := range lines {
		u.text(l, (u.w-measure(l, st))/2, r.y+12+float64(i)*st.lineHeight(), st, u.onDark)
	}
}

// The bar over a stream is always dark, whatever the system prefers.
var barTheme = func() theme {
	t := darkTheme
	t.panel, t.line = hex(0x17353e), hex(0x3a606a)
	return t
}()

// bar is the toolbar at the top. It shows when the mouse comes near.
func (v *view) bar(u *ui, overlay bool) rect {
	captured := v.input.captured
	pinned := u.popup != nil && strings.HasPrefix(u.popupID, "bar.") || v.status != "" && v.sess == nil
	if !captured && u.in.y < 56 && u.in.y >= 0 && !overlay && !u.in.down {
		v.barTill = u.now.Add(1200 * time.Millisecond)
	}
	want := 0.0
	if pinned || u.now.Before(v.barTill) && !captured {
		want = 1
	}
	v.barAt += (want - v.barAt) * .35
	if math.Abs(want-v.barAt) < .02 {
		v.barAt = want
	}
	if v.barAt == 0 {
		return rect{}
	}
	type item struct {
		id, label, icon string
		on, quiet       bool
		do              func(x float64)
	}
	var items []item
	add := func(cond bool, it item) {
		if cond {
			items = append(items, it)
		}
	}
	add(true, item{id: "bar.home", icon: "home", quiet: true, do: func(float64) { v.a.show(nil) }})
	add(len(v.displays) > 1, item{id: "bar.display", label: v.displayName(), icon: "screen", do: v.displayMenu})
	add(v.sess != nil && v.pictured, item{id: "bar.keys", label: "操作", icon: "keys", do: v.keysMenu})
	add(v.features[stream.FeatureFiles], item{id: "bar.files", label: "文件", icon: "folder", do: func(float64) { v.a.browse(v.ref()) }})
	mouse := "普通鼠标"
	if v.input.off {
		mouse = "只看不控"
	} else if v.input.rel {
		mouse = "游戏鼠标"
	}
	add(true, item{id: "bar.mouse", label: mouse, icon: "mouse", on: v.input.rel || v.input.off, do: v.mouseMenu})
	add(true, item{id: "bar.stats", label: "统计", icon: "stats", on: v.show, do: func(float64) { v.show = !v.show }})
	add(true, item{id: "bar.set", label: "画质", icon: "gear", do: v.qualityMenu})
	add(true, item{id: "bar.full", label: "全屏", icon: "full", on: ebiten.IsFullscreen(), do: func(float64) { v.toggleFull() }})
	add(true, item{id: "bar.quit", label: "断开", icon: "power", do: func(float64) { v.a.quit(v) }})

	old := u.theme
	u.theme = barTheme
	defer func() { u.theme = old }()
	name := v.a.title(v.name)
	width := func(labels bool) float64 {
		w := 10 + min(measure(name, styleBold), 180) + 24
		for _, it := range items {
			w += 36
			if labels && it.label != "" {
				w += measure(it.label, styleBtn) + 7
			}
		}
		return w
	}
	labels := width(true) < u.w-16
	w := width(labels)
	r := rect{(u.w - w) / 2, -48 + 48*v.barAt, w, 46}
	u.shadow(r, 13)
	u.fill(rect{r.x, r.y - 14, r.w, r.h + 14}, 13, u.panel)
	x := r.x + 5
	nw := min(measure(name, styleBold), 180)
	u.textIn(name, rect{x + 11, r.y, nw + 1, r.h}, styleBold, u.onDark)
	x += nw + 24
	for _, it := range items {
		bw := 36.0
		if labels && it.label != "" {
			bw += measure(it.label, styleBtn) + 7
		}
		b := rect{x, r.y + 5, bw, 36}
		hover, clicked := u.click(it.id, b, true)
		col := u.onDark
		if it.id == "bar.quit" {
			col = u.bad
		}
		if it.on {
			u.fill(b, 8, u.onDark)
			col = hex(0x14313a)
		} else if hover {
			u.fill(b, 8, hex(0x2a505b))
		}
		u.icon(it.icon, rect{x + 9, b.y + 9, 18, 18}, col)
		if labels {
			u.textIn(it.label, rect{x + 34, b.y, bw, 36}, styleBtn, col)
		}
		if clicked {
			u.focus = ""
			it.do(x)
		}
		x += bw
	}
	if r.has(u.in.x, u.in.y) {
		v.barTill = u.now.Add(1200 * time.Millisecond)
	}
	return r
}

func (v *view) displayName() string {
	if v.display > 0 && v.display <= len(v.displays) {
		return "显示器 " + strconv.Itoa(v.display)
	}
	return "默认显示器"
}

func (v *view) displayMenu(x float64) {
	items := []menuItem{{label: "默认显示器", checked: v.display == 0, do: func() { v.setDisplay(0) }}}
	for i, d := range v.displays {
		size := fmt.Sprintf("%d×%d", d.W, d.H)
		if d.Primary {
			size = "主，" + size
		}
		items = append(items, menuItem{label: "显示器 " + strconv.Itoa(i+1), hint: size, checked: v.display == i+1, do: func() { v.setDisplay(i + 1) }})
	}
	v.a.u.menu("bar.display", x, 50, 180, items)
}

func (v *view) setDisplay(n int) {
	if v.sess == nil {
		return
	}
	v.display = n
	if v.a.set.Displays == nil {
		v.a.set.Displays = map[string]int{}
	}
	v.a.set.Displays[v.name] = n
	v.a.saveSettings()
	v.input.release()
	v.status = "正在切换显示器…"
	v.sess.SetDisplay(n)
}

// presets for the picture.
var presets = []struct {
	label, hint, res, fps string
	bitrate               int
}{
	{"流畅", "网络慢时用，720p", "1280x720", "60", 5},
	{"均衡", "1080p，60 帧", "1920x1080", "60", 20},
	{"清晰", "看文字、改图，原始分辨率", "0x0", "60", 50},
	{"游戏", "1080p，120 帧", "1920x1080", "120", 40},
}

func (v *view) qualityMenu(x float64) {
	set := &v.a.set
	var items []menuItem
	for _, p := range presets {
		items = append(items, menuItem{label: p.label, hint: p.hint, checked: set.Res == p.res && set.FPS == p.fps && set.Bitrate == p.bitrate,
			do: func() { set.Res, set.FPS, set.Bitrate = p.res, p.fps, p.bitrate; v.a.settingsChanged() }})
	}
	items = append(items,
		menuItem{label: "网络不好时自动降低码率", checked: !set.Fixed, line: true, do: func() { set.Fixed = !set.Fixed; v.a.settingsChanged() }},
		menuItem{label: "全部设置…", line: true, do: func() { v.input.release(); v.a.dialog = &settingsDialog{} }})
	v.a.u.menu("bar.set", x, 50, 280, items)
}

func (v *view) mouseMenu(x float64) {
	set := func(rel, off bool) func() {
		return func() {
			v.input.release()
			v.input.rel, v.input.off = rel, off
			if rel {
				v.a.toast("点一下画面，锁定指针", 2500*time.Millisecond)
			}
		}
	}
	v.a.u.menu("bar.mouse", x, 50, 260, []menuItem{
		{label: "普通鼠标", hint: "办公", checked: !v.input.rel && !v.input.off, do: set(false, false)},
		{label: "游戏鼠标", hint: "锁定指针", checked: v.input.rel && !v.input.off, do: set(true, false)},
		{label: "只看不控", hint: "不发键盘和鼠标", checked: v.input.off, do: set(false, true)},
	})
}

func (v *view) toggleMouse() {
	v.input.release()
	v.input.rel = !v.input.rel
	if v.input.rel {
		v.a.toast("点一下画面，锁定指针", 2500*time.Millisecond)
	}
}

func (v *view) toggleFull() {
	v.input.release()
	ebiten.SetFullscreen(!ebiten.IsFullscreen())
}

func (v *view) statistics(u *ui) {
	st := v.stats
	path := "中继"
	if st.Path.Direct {
		path = "直连 " + st.Path.Endpoint
	}
	rtt := "-"
	if st.RTT > 0 {
		rtt = fmt.Sprintf("%.1f 毫秒", float64(st.RTT.Microseconds())/1000)
	}
	rows := [][2]string{
		{"路径", path},
		{"往返延迟", rtt},
		{"帧率", fmt.Sprintf("收到 %.0f，显示 %d", st.FPS, v.fps)},
		{"码率", fmt.Sprintf("%.1f Mbps", st.Kbps/1000)},
		{"解码", fmt.Sprintf("%.1f 毫秒", v.pic.took())},
		{"丢包修复", fmt.Sprintf("%d，丢帧 %d，跳过 %d", st.Recovered, st.Lost, st.Skipped)},
		{"画面", fmt.Sprintf("%d×%d", v.screen.w, v.screen.h)},
		{"解码器", v.pic.decoder()},
	}
	w := 0.0
	for _, r := range rows {
		w = max(w, measure(r[1], styleSmall))
	}
	r := rect{12, 12 + 46*v.barAt, w + 108, float64(len(rows))*22 + 18}
	u.fill(r, 10, nrgba{R: 0x0c, G: 0x22, B: 0x29, A: 215})
	for i, row := range rows {
		y := r.y + 9 + float64(i)*22
		u.text(row[0], r.x+14, y, styleSmall, u.onDarkMuted)
		u.text(row[1], r.x+92, y, styleSmall, u.onDark)
	}
}

// ---- keys and actions ----

// Linux key codes, as they go over the wire.
const (
	kEsc, k3, k4, kTab, kQ, kW, kE, kR, kT = 1, 4, 5, 15, 16, 17, 18, 19, 20
	kCtrl, kS, kD, kShift, kX, kM          = 29, 31, 32, 42, 45, 50
	kAlt, kSpace, kCaps, kF4, kPrint       = 56, 57, 58, 62, 99
	kUp, kMeta                             = 103, 125
	kRCtrl, kRAlt, kRShift                 = 97, 100, 54
)

type shortcut struct {
	label, keys string
	codes       []uint16
}

var shortcuts = map[string][]shortcut{
	"windows": {
		{"开始菜单", "Win", []uint16{kMeta}}, {"切换窗口", "Alt+Tab", []uint16{kAlt, kTab}}, {"任务视图", "Win+Tab", []uint16{kMeta, kTab}},
		{"显示桌面", "Win+D", []uint16{kMeta, kD}}, {"文件资源管理器", "Win+E", []uint16{kMeta, kE}}, {"运行", "Win+R", []uint16{kMeta, kR}},
		{"任务管理器", "Ctrl+Shift+Esc", []uint16{kCtrl, kShift, kEsc}}, {"关闭窗口", "Alt+F4", []uint16{kAlt, kF4}},
		{"截图", "Win+Shift+S", []uint16{kMeta, kShift, kS}},
	},
	"darwin": {
		{"聚焦搜索", "⌘ 空格", []uint16{kMeta, kSpace}}, {"切换应用", "⌘ Tab", []uint16{kMeta, kTab}}, {"调度中心", "⌃ ↑", []uint16{kCtrl, kUp}},
		{"关闭窗口", "⌘ W", []uint16{kMeta, kW}}, {"退出应用", "⌘ Q", []uint16{kMeta, kQ}}, {"强制退出", "⌥ ⌘ Esc", []uint16{kMeta, kAlt, kEsc}},
		{"截取全屏", "⇧ ⌘ 3", []uint16{kMeta, kShift, k3}}, {"截取区域", "⇧ ⌘ 4", []uint16{kMeta, kShift, k4}},
	},
	"linux": {
		{"活动 / 开始", "Super", []uint16{kMeta}}, {"切换窗口", "Alt+Tab", []uint16{kAlt, kTab}}, {"关闭窗口", "Alt+F4", []uint16{kAlt, kF4}},
		{"终端", "Ctrl+Alt+T", []uint16{kCtrl, kAlt, kT}}, {"截图", "PrtSc", []uint16{kPrint}},
	},
}

func (v *view) keysMenu(x float64) {
	var items []menuItem
	if v.features[stream.FeatureSAS] {
		items = append(items, menuItem{label: "安全界面（登录、改密码）", hint: "Ctrl+Alt+Del", do: func() { v.action(stream.ActionSAS) }})
	}
	list := shortcuts[v.os]
	if list == nil {
		list = shortcuts["windows"]
	}
	for _, s := range list {
		items = append(items, menuItem{label: s.label, hint: s.keys, do: func() { v.input.combo(s.codes) }})
	}
	line := true
	if big := v.clip.big; big != nil {
		items = append(items, menuItem{label: big.label, line: line, do: big.do})
		line = false
	}
	if v.features[stream.FeatureText] {
		items = append(items, menuItem{label: "输入文字…", line: line, do: v.askText})
		line = false
	}
	if v.features[stream.FeatureLock] {
		items = append(items, menuItem{label: "锁定主机屏幕", line: line, do: v.lock})
		line = false
	}
	if v.features[stream.FeaturePrivacy] {
		items = append(items, menuItem{label: "隐私屏：对方的显示器变黑", checked: v.private, line: line, do: func() { v.setPrivacy(!v.private) }})
	}
	items = append(items, menuItem{label: "保存截图", line: true, do: v.saveShot})
	if v.features[stream.FeaturePower] {
		ask := func(what, text, act string) func() {
			return func() {
				v.input.release()
				v.a.dialog = &askDialog{title: "让 " + v.a.title(v.name) + " " + what + "？", text: text, ok: what, cancel: true, do: func() { v.action(act) }}
			}
		}
		wake := "它现在不支持远程唤醒，之后要到那台电脑跟前才能打开。"
		if p := v.a.peer(v.name); p != nil && len(p.Wake) > 0 {
			wake = "之后可以在主页点它的显示器来唤醒。"
		}
		items = append(items,
			menuItem{label: "睡眠", line: true, do: ask("睡眠", wake, stream.ActionSleep)},
			menuItem{label: "重新启动", do: ask("重新启动", "没保存的内容可能会丢失。", stream.ActionRestart)},
			menuItem{label: "关机", do: ask("关机", "没保存的内容可能会丢失。"+wake, stream.ActionShutdown)})
	}
	v.a.u.menu("bar.keys", x, 50, 260, items)
}

func (v *view) setPrivacy(on bool) {
	v.private = on
	if on {
		v.action(stream.ActionPrivacyOn)
		v.a.toast("对方的显示器已变黑，它自己的键盘和鼠标也不起作用", 4*time.Second)
	} else {
		v.action(stream.ActionPrivacyOff)
		v.a.toast("对方的显示器已恢复", 2500*time.Millisecond)
	}
}

// saveShot writes the picture that is showing to a file.
func (v *view) saveShot() {
	if v.screen.last == nil {
		return
	}
	img := v.screen.last.RGBA()
	name := safeName(v.a.title(v.name) + " " + time.Now().Format("2006-01-02 15.04.05") + ".png")
	go func() {
		path := freeName(filepath.Join(downloadsDir(), name))
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			err = png.Encode(f, img)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		v.a.post(func() {
			if err != nil {
				v.a.toast("没能保存截图："+err.Error(), 6*time.Second)
				return
			}
			v.a.toast("截图保存在 "+path, 4*time.Second)
		})
	}()
}

func (v *view) action(a string) {
	if v.sess != nil {
		v.sess.Action(a)
	}
}

func (v *view) lock() {
	do := func() { v.action(stream.ActionLock); v.a.toast("已请求锁定主机屏幕", 2500*time.Millisecond) }
	if v.features[stream.FeatureSecure] {
		do()
		return
	}
	// Unlocking needs the lock screen, which a host running as a normal user
	// cannot see or control on Windows.
	text := "锁定后可能不能远程解锁，要看主机的系统在锁屏时让不让抓屏和输入。"
	if v.os == "windows" {
		text = "锁定后不能远程解锁：主机现在是以普通方式运行的，看不到 Windows 的锁屏。装成系统服务就可以。"
	}
	v.a.dialog = &askDialog{title: "锁定 " + v.a.title(v.name) + " 的屏幕？", text: text, ok: "锁定", cancel: true, do: do}
}

func (v *view) askText() {
	v.a.dialog = &askDialog{title: "在主机上输入文字", text: "不受主机的键盘布局和输入法影响。", ok: "输入", input: true,
		with: func(s string) { v.input.typeText(s) }}
}

// ---- messages ----

var explanations = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`^another client started streaming`), "另一台设备开始控制这台主机了。同一时间只能有一台。"},
	{regexp.MustCompile(`^cannot reach host`), "连不上这台主机。请确认它开着、连着网络。"},
	{regexp.MustCompile(`^unknown host`), "网络里没有这台主机。"},
	{regexp.MustCompile(`^connection to host lost`), "和主机的连接断了，没能恢复。请确认主机开着、连着网络。"},
	{regexp.MustCompile(`^bad hello`), "主机的回应看不懂。请把两边都更新到最新版。"},
	{regexp.MustCompile(`^not paired`), "还没有和这台主机配对，请重新连接。"},
	{regexp.MustCompile(`^wrong password`), "密码不对。"},
	{regexp.MustCompile(`^no password is set`), "那台电脑没有设置访问密码，请用 PIN。"},
	{regexp.MustCompile(`^the password needs`), "密码太短，至少 6 个字。"},
	{regexp.MustCompile(`^needs Windows 10 2004`), "那台电脑的 Windows 太旧，隐私屏需要 Windows 10 2004 以上。"},
	{regexp.MustCompile(`^wrong PIN, too many`), "输错太多次，这个 PIN 已经作废。请点“换一个 PIN”。"},
	{regexp.MustCompile(`^wrong PIN`), "PIN 不对，请再看一下主机屏幕。"},
	{regexp.MustCompile(`^no pairing in progress`), "这个 PIN 已经过期。请点“换一个 PIN”。"},
	{regexp.MustCompile(`^too many wrong PINs: pairing is locked`), "输错太多次，配对已锁定。请重新启动主机上的 Remote。"},
	{regexp.MustCompile(`^too many wrong PINs`), "输错太多次，请一小时后再试。"},
	{regexp.MustCompile(`^too many PIN requests`), "请求 PIN 太频繁，请稍后再试。"},
	{regexp.MustCompile(`^the host is too old to update`), "版本太旧，不会自己更新。请在那台电脑上手动装一次新版本，以后就能从这里更新。"},
	{regexp.MustCompile(`^(this host cannot update itself|not allowed)`), "那台电脑不允许这样做。"},
	{regexp.MustCompile(`^the clipboard has changed`), "对方的剪贴板已经换了内容。"},
	{regexp.MustCompile(`^too many files`), "文件太多（最多 3000 个），请先压缩成一个文件。"},
	{regexp.MustCompile(`^the picture is too big`), "图片太大。"},
	{regexp.MustCompile(`^already updating`), "它正在更新。"},
	{regexp.MustCompile(`^h264 needs ffmpeg`), "主机上没有 ffmpeg，不能用 H.264。请在设置里把编码改成 JPEG，或者在主机上换用自带 ffmpeg 的版本。"},
	{regexp.MustCompile(`needs ffmpeg`), "主机上没有 ffmpeg，抓不到画面。请在主机上换用自带 ffmpeg 的版本。"},
}

// explain puts the messages of the host and the network code in plain words.
func explain(s string) string {
	for _, e := range explanations {
		if e.re.MatchString(s) {
			return e.text
		}
	}
	return s
}

// ---- pictures ----

// pictures decodes frames in a goroutine and keeps the newest one.
type pictures struct {
	in   chan client.Frame
	stop chan struct{}

	mu     sync.Mutex
	latest *decode.Picture
	ms     float64
	name   string
}

func (p *pictures) start(v *view) {
	p.close()
	input, stop := make(chan client.Frame, 8), make(chan struct{})
	p.in, p.stop = input, stop
	logf := v.a.o.Logf
	ffmpeg := ""
	if v.a.o.FFmpeg != nil {
		ffmpeg = v.a.o.FFmpeg()
	}
	ask := func() {
		v.a.post(func() {
			if v.sess != nil {
				v.sess.RequestKeyframe()
			}
		})
	}
	go func() {
		var dec decode.Decoder
		var began atomic.Int64 // when the last frame came in
		codec, bad, needKey := "", 0, true
		var in, out atomic.Int32 // frames and pictures of this decoder
		var opened time.Time
		// giveUp has the host use another codec, if there is one.
		giveUp := func(codec string, err error) bool {
			if codec != "hevc" && codec != "av1" {
				return false
			}
			logf("app: %s does not work here: %v", codec, err)
			v.a.post(func() {
				if v.a.failed == nil {
					v.a.failed = map[string]bool{}
				}
				v.a.failed[codec] = true
				v.a.applyVideo()
			})
			return true
		}
		o := decode.Options{FFmpeg: ffmpeg, Logf: logf, Out: func(pic *decode.Picture) {
			p.mu.Lock()
			if p.latest != nil {
				p.latest.Free()
			}
			out.Add(1)
			p.latest = pic
			p.ms += (float64(time.Now().UnixMicro()-began.Load())/1000 - p.ms) * .1
			p.mu.Unlock()
			v.a.newPicture()
		}}
		defer func() {
			if dec != nil {
				dec.Close()
			}
		}()
		for {
			var f client.Frame
			select {
			case <-stop:
				return
			case f = <-input:
			}
			if needKey && !f.Key {
				continue
			}
			kind := codec
			if f.Key {
				kind = decode.Kind(f.Data)
			}
			if dec == nil || kind != codec {
				if kind != codec {
					bad, o.Simple, o.NoSystem = 0, false, false
				}
				codec, needKey = kind, true
				opened = time.Now()
				in.Store(0)
				out.Store(0)
				if dec != nil {
					dec.Close()
				}
				var err error
				if dec, err = decode.New(kind, o); err != nil {
					logf("app: %v", err)
					dec = nil
					if !giveUp(kind, err) {
						v.a.post(func() { v.status = "这台电脑不能解码画面：" + err.Error() })
					}
					time.Sleep(time.Second)
					continue
				}
				p.mu.Lock()
				p.name = dec.Name()
				p.mu.Unlock()
			}
			began.Store(time.Now().UnixMicro())
			err := dec.Decode(f.Data, f.PTS)
			if err == nil && in.Add(1) > 60 && out.Load() == 0 && time.Since(opened) > 5*time.Second {
				err, bad = errors.New("no pictures come out"), 2
			}
			if err != nil {
				logf("app: decoding: %v", err)
				needKey = true
				if bad++; bad > 2 || errors.Is(err, decode.ErrLate) {
					// Start afresh: with ffmpeg, then without the graphics
					// card, then with another codec.
					switch {
					case !o.NoSystem && codec != "h264":
						o.NoSystem = true
					case !o.Simple:
						o.Simple = true
					default:
						giveUp(codec, err)
					}
					bad = 0
					dec.Close()
					dec = nil
				}
				ask()
				continue
			}
			needKey, bad = false, 0
		}
	}()
}

// push takes a frame; false if decoding cannot keep up.
func (p *pictures) push(f client.Frame) bool {
	select {
	case p.in <- f:
		return true
	default:
		return false
	}
}

func (p *pictures) close() {
	if p.stop != nil {
		close(p.stop)
		p.stop = nil
	}
}

func (p *pictures) took() float64 { p.mu.Lock(); defer p.mu.Unlock(); return p.ms }
func (p *pictures) decoder() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.name
}

// fetch puts the newest picture into s; false if it is there already.
func (p *pictures) fetch(s *screenImage) bool {
	p.mu.Lock()
	pic := p.latest
	p.latest = nil
	p.mu.Unlock()
	if pic == nil {
		return false
	}
	s.set(pic)
	return true
}

// ---- the bit rate ----

// adapter lowers the bit rate while pictures get lost on the way or the host
// holds them back because the network is too slow, and tries
// more again when it has been fine for a while. Every change restarts the
// host's encoder, so there are few.
type adapter struct {
	kbps    int // 0: as much as the settings allow
	bad     int // recent seconds with trouble
	calm    int // seconds without
	patient int // seconds of calm before the next try
	changed time.Time
}

const leastKbps = 1500

// second gets the statistics of one second and tells whether to change.
func (a *adapter) second(st client.Stats, most int, now time.Time) bool {
	if st.Lost > 0 {
		a.bad, a.calm = min(a.bad+2, 8), 0
	} else {
		a.bad, a.calm = max(a.bad-1, 0), a.calm+1
	}
	cur := most
	if a.kbps > 0 {
		cur = min(a.kbps, most)
	}
	switch {
	case a.bad >= 4 && cur > leastKbps && now.Sub(a.changed) > 6*time.Second:
		if a.kbps > 0 && now.Sub(a.changed) < 30*time.Second {
			a.patient = min(max(a.patient, 20)*2, 300) // the last try was too much
		}
		a.kbps, a.bad, a.calm, a.changed = max(cur*6/10, leastKbps), 0, 0, now
		return true
	case a.kbps > 0 && a.calm >= max(a.patient, 20):
		a.calm, a.changed = 0, now
		if a.kbps = a.kbps * 14 / 10; a.kbps >= most {
			a.kbps = 0
		}
		return true
	}
	return false
}
