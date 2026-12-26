//go:build windows || darwin || desktop

package app

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/update"
)

// The home page: this computer on the left, the others on the right.

func osName(s string) string {
	switch s {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	}
	return s
}

func (a *app) home(u *ui) {
	u.fill(rect{0, 0, u.w, u.h}, 0, u.wall)
	margin := 32.0
	if u.w < 760 {
		margin = 20
	}
	u.scrollArea("home", rect{0, 0, u.w, u.h}, func(r rect) float64 {
		x, w := r.x+margin, u.w-2*margin
		if w > 1180 {
			x, w = (u.w-1180)/2, 1180
		}
		y := r.y + 24
		a.header(u, rect{x, y, w, 38})
		y += 38 + 34
		s := a.state
		switch {
		case s == nil:
			u.text("正在读取…", x, y, styleText, u.muted)
			y += 40
		case !s.Joined || a.joining:
			y += a.joinForm(u, x, y, min(w, 580))
		case w >= 760:
			left := a.thisComputer(u, x, y, 320)
			right := a.computers(u, x+320+44, y, w-320-44)
			y += max(left, right)
		default:
			y += a.computers(u, x, y, w) + 36
			y += a.thisComputer(u, x, y, min(w, 420))
		}
		return y + 36 - r.y
	})
}

func (a *app) header(u *ui, r rect) {
	logo(u, rect{r.x, r.y + 4, 30, 30})
	u.textIn("Remote", rect{r.x + 40, r.y, 200, r.h}, styleBrand, u.ink)
	x := r.x + r.w
	if a.state != nil && a.state.Joined && !a.joining {
		bw := u.buttonWidth("设置", buttonOpts{icon: "gear"})
		x -= bw
		if _, ok := u.button("settings", "设置", x, r.y, buttonOpts{icon: "gear"}); ok {
			a.dialog = &settingsDialog{}
		}
		for i := len(a.views) - 1; i >= 0; i-- {
			v := a.views[i]
			label := "回到 " + a.title(v.name)
			bw := u.buttonWidth(label, buttonOpts{kind: btnPrimary, icon: "screen"})
			x -= bw + 10
			if _, ok := u.button("view:"+v.name, label, x, r.y, buttonOpts{kind: btnPrimary, icon: "screen"}); ok {
				a.show(v)
			}
		}
	}
}

func logo(u *ui, r rect) {
	k := r.w / 32
	at := func(x, y, w, h float64) rect { return rect{r.x + x*k, r.y + y*k, w * k, h * k} }
	u.fill(at(2, 4, 28, 20), 4*k, u.ink)
	u.fill(at(5, 7, 22, 14), 1.5*k, u.lit)
	u.fill(at(13, 24, 6, 3), 0, u.ink)
	u.fill(at(9, 27, 14, 2), 0, u.ink)
}

// monitor draws a computer and returns the area of its screen for text.
func monitor(u *ui, r rect, screen nrgba, focused bool) rect {
	mid := r.x + r.w/2
	u.fill(rect{mid - 23, r.y + r.h - 29, 46, 24}, 0, u.bezel)
	u.fill(rect{mid - 58, r.y + r.h - 6, 116, 6}, 3, u.bezel)
	box := rect{r.x, r.y, r.w, r.h - 27}
	u.fill(box, 13, u.bezel)
	u.fill(box.inset(8), 5, screen)
	if focused {
		u.stroke(box.inset(-3), 16, 2.5, u.link)
	}
	return rect{box.x + 24, box.y + 21, box.w - 48, box.h - 43}
}

func (a *app) thisComputer(u *ui, x, y, w float64) float64 {
	s, top := a.state, y
	h := 232.0
	if n := len(s.Pending); n > 0 {
		h = 150 + float64(n)*96
	}
	bg, fg, fg2 := u.dark, u.onDark, u.onDarkMuted
	if s.Running {
		bg, fg, fg2 = u.lit, u.onLit, u.onLitMuted
	}
	g := monitor(u, rect{x, y, w, h}, bg, false)
	head := "这台电脑"
	if len(s.Pending) > 0 {
		head = "请求配对"
	}
	u.text(head, g.x, g.y, styleSmall, fg2)
	if ip := a.self.IP; ip != "" {
		u.text(ip, g.x+g.w-measure(ip, styleSmall), g.y, styleSmall, fg2)
	}
	if len(s.Pending) > 0 {
		at := g.y + 36
		for _, p := range s.Pending {
			u.textIn("在“"+p.Name+"”上输入", rect{g.x, at, g.w, 22}, styleText, fg2)
			u.text(p.PIN, g.x, at+18, stylePIN, fg)
			at += 96
		}
	} else {
		say := "可以被连接"
		switch {
		case !s.Running && s.Installed:
			say = "已安装，但没有在运行"
		case !s.Running:
			say = "现在不能被控制"
		case s.Status != "":
			say = s.Status
		}
		lines := wrap(say, g.w, styleText)
		ty := g.y + g.h - float64(len(lines))*styleText.lineHeight()
		for i, l := range lines {
			u.text(l, g.x, ty+float64(i)*styleText.lineHeight(), styleText, fg2)
		}
		bigName(u, s.Name, g.x, ty-4, g.w, fg)
	}
	y += h + 20

	busy := a.busy["host"]
	if !s.Running {
		u.text("让这台电脑能被控制", x, y, styleH2, u.ink)
		y += 34
		hint := "登录桌面后自动运行。"
		wake := ""
		switch runtime.GOOS {
		case "windows":
			hint = "会请你确认管理员权限。装成系统服务后，开机就能连，锁屏和登录界面也能操作。"
			wake = "允许远程开机：打开网卡的唤醒功能，并关闭 Windows 的“快速启动”（开机会慢几秒）"
		case "darwin":
			hint = "装好后，请在弹出的系统设置里打开“屏幕录制”和“辅助功能”。"
			wake = "允许远程唤醒：打开“唤醒以供网络访问”。Mac 睡眠时能叫醒，关机后不能"
		}
		y += u.para(hint, x, y, w, styleText, u.muted) + 14
		if wake != "" {
			ch, _ := u.check("wake", wake, x, y, w, &a.wake)
			y += ch + 16
		}
		label := "安装"
		if s.Installed {
			label = "重新安装"
		}
		if busy != "" {
			label = busy
		}
		bw, ok := u.button("install", label, x, y, buttonOpts{kind: btnPrimary, disabled: busy != ""})
		if ok {
			a.install()
		}
		if s.Installed {
			if _, ok := u.button("uninstall", "取消自启", x+bw+10, y, buttonOpts{disabled: busy != ""}); ok {
				a.askUninstall()
			}
		}
		y += btnHeight + 10
	} else {
		if update.Newer(a.o.Version, s.Version) {
			has := "更早的版本"
			if s.Version != "" {
				has = " " + s.Version
			}
			y += u.para("后台运行的主机还是"+has+"，这个窗口是 "+strings.TrimPrefix(a.o.Version, "v")+"。", x, y, w, styleText, u.muted) + 2
			label := "重新安装主机"
			if busy != "" {
				label = busy
			}
			if _, ok := u.linkText("reinstall", label, x, y, styleText); ok && busy == "" {
				a.install()
			}
			y += 24 + 18
		}
		u.text("访问密码", x, y, styleBold, u.ink)
		y += 26
		say, does := "没有设置。设了以后，第一次连接可以输密码，不用有人在这边看 PIN。", "设置密码"
		if s.Password {
			say, does = "已设置。第一次连接时输入它，就不用看 PIN。", "修改"
		}
		y += u.para(say, x, y, w, styleText, u.muted) + 2
		lw, ok := u.linkText("password", does, x, y, styleText)
		if ok {
			a.askPassword()
		}
		if s.Password {
			if _, ok := u.linkText("password.off", "删除", x+lw+18, y, styleText); ok {
				a.setPassword("")
			}
		}
		y += 24
		if e := a.errs["password"]; e != "" {
			y += u.para(e, x, y, w, styleText, u.bad)
		}
		y += 18
		if len(s.Clients) == 0 {
			y += u.para("第一次连接时，这里会显示配对用的 PIN。", x, y, w, styleText, u.muted) + 14
		} else {
			u.text("能控制这台电脑的设备", x, y, styleBold, u.ink)
			y += 28
			for _, c := range s.Clients {
				u.fill(rect{x, y, w, 1.5}, 0, u.line)
				u.textIn(c.Name, rect{x, y + 6, w - 90, 24}, styleText, u.ink)
				u.textIn(c.Since.Local().Format("2006-01-02")+" 配对", rect{x, y + 27, w - 90, 20}, styleSmall, u.muted)
				lw := measure("取消配对", styleSmall)
				if _, ok := u.linkText("unpair:"+c.Key, "取消配对", x+w-lw, y+17, styleSmall); ok {
					a.askUnpair(c)
				}
				y += 54
			}
			y += 10
		}
		if s.Installed {
			label := "停止并取消自启"
			if busy != "" {
				label = busy
			}
			if _, ok := u.button("uninstall", label, x, y, buttonOpts{disabled: busy != ""}); ok {
				a.askUninstall()
			}
			y += btnHeight + 10
		}
	}
	if e := a.errs["host"]; e != "" {
		y += u.para(e, x, y+4, w, styleText, u.bad) + 8
	}
	return y - top
}

// bigName writes a computer's name in at most two lines that end at y.
func bigName(u *ui, name string, x, y, w float64, col nrgba) {
	lh := math.Round(styleName.size * 1.22)
	lines := wrap(name, w, styleName)
	if len(lines) > 2 {
		lines = []string{lines[0], cut(strings.Join(lines[1:], ""), w, styleName)}
	}
	for i, l := range lines {
		u.text(l, x, y-float64(len(lines)-i)*lh-(styleName.lineHeight()-lh)/2, styleName, col)
	}
}

func (a *app) computers(u *ui, x, y, w float64) float64 {
	top := y
	switch {
	case len(a.peers) == 0 && a.netErr != "":
		u.text("没能加入网络", x, y, styleH2, u.ink)
		y += 32
		y += u.para(a.netErr, x, y, w, styleText, u.bad) + 14
		if _, ok := u.linkText("change", "换一个网络", x, y, styleText); ok {
			a.changeNetwork()
		}
		return y + 30 - top
	case !a.online:
		u.text("正在加入网络…", x, y, styleText, u.muted)
		return 40
	case len(a.peers) == 0:
		u.stroke(rect{x + 4, y + 4, min(w, 560) - 8, 132}, 10, 8, u.line)
		u.text("还没有可以连接的电脑", x+30, y+30, styleH2, u.ink)
		u.para("在要被控制的电脑上打开 Remote，加入同一个网络，再点“安装”，它就会出现在这里。", x+30, y+62, min(w, 560)-60, styleText, u.muted)
		return 150
	}
	const gap, cardH = 26.0, 205.0
	cols := max(1, int((w+gap)/(250+gap)))
	cw := min((w-gap*float64(cols-1))/float64(cols), 380)
	for i, p := range a.peers {
		r := rect{x + float64(i%cols)*(cw+gap), y + float64(i/cols)*(cardH+22), cw, cardH}
		a.card(u, r, p)
	}
	y += math.Ceil(float64(len(a.peers))/float64(cols))*(cardH+22) - 22
	if a.note != "" {
		col := u.ink
		if a.noteBad {
			col = u.bad
		}
		y += 22 + u.para(a.note, x, y+22, min(w, 680), styleText, col)
	}
	return y - top
}

func (a *app) card(u *ui, r rect, p peer) {
	since, waking := a.waking[p.Name]
	canWake := !p.Online && len(p.Wake) > 0
	id := "host:" + p.Name
	more := rect{r.x + r.w - 46, r.y + r.h - 27 - 46, 34, 34}
	overMore, menu := u.click("more:"+p.Name, more, true)
	box := rect{r.x, r.y, r.w, r.h - 27}
	menu = menu || u.over(box) && u.in.menu
	hover, clicked := u.click(id, box, (p.Online || canWake && !waking) && !overMore)
	bg, fg, fg2 := u.dark, u.onDark, u.onDarkMuted
	say := "离线"
	switch {
	case p.Online:
		bg, fg, fg2 = u.lit, u.onLit, u.onLitMuted
		if hover {
			bg = u.litHover
		}
		say = "可以连接"
		if p.path.Direct {
			if ms := p.path.Latency.Milliseconds(); ms < 1 {
				say = "可以连接，延迟不到 1 毫秒"
			} else {
				say = fmt.Sprintf("可以连接，延迟 %d 毫秒", ms)
			}
		}
		if v := a.viewOf(p.Name); v != nil {
			say = "已连接，点击回到画面"
		}
	case waking:
		// The screen warms up while the computer starts.
		t := (1 - math.Cos(u.now.Sub(since).Seconds()*math.Pi/1.8)) / 2
		bg = mix(u.dark, u.lit, .34*math.Round(t*24)/24)
		fg2 = u.onDark
		say = fmt.Sprintf("正在唤醒… %d 秒", int(u.now.Sub(since)/time.Second))
	case canWake:
		if hover {
			bg = mix(u.dark, u.lit, .16)
		}
		fg2 = u.onDark
		say = "离线，点击开机"
		if p.OS == "darwin" {
			say = "离线，点击唤醒"
		}
	default:
		fg = u.onDarkMuted
	}
	g := monitor(u, r, bg, u.focus == id && u.byKeys)
	u.text(osName(p.OS), g.x, g.y, styleSmall, fg2)
	u.text(p.IP, g.x+g.w-measure(p.IP, styleSmall), g.y, styleSmall, fg2)
	ty, sx := g.y+g.h-styleText.lineHeight(), g.x
	if canWake && !waking {
		u.icon("power", rect{g.x, ty + 3, 17, 17}, fg2)
		sx += 24
	}
	u.textIn(say, rect{sx, ty, g.w - (sx - g.x), styleText.lineHeight()}, styleText, fg2)
	bigName(u, a.title(p.Name), g.x, ty-4, g.w, fg)
	if overMore {
		u.fill(more, 8, alpha(fg, .14))
	}
	u.icon("more", more.inset(5), fg)
	u.ring("more:"+p.Name, more, 8)
	if menu {
		a.cardMenu(p, canWake && !waking)
	} else if clicked {
		if p.Online {
			a.open(p.Node)
		} else {
			a.wakePeer(p)
		}
	}
}

func (a *app) cardMenu(p peer, canWake bool) {
	var items []menuItem
	if p.Online {
		items = append(items,
			menuItem{label: "连接", icon: "screen", do: func() { a.open(p.Node) }},
			menuItem{label: "只看不控", do: func() {
				a.open(p.Node)
				a.cur.input.off = true
			}},
			menuItem{label: "传文件", do: func() { a.browse(hostRef{p.Key.String(), p.Name}) }})
	}
	if canWake {
		items = append(items, menuItem{label: "开机或唤醒", do: func() { a.wakePeer(p) }})
	}
	if p.Online {
		items = append(items, menuItem{label: "更新…", do: a.askUpdates})
	}
	items = append(items, menuItem{label: "改名…", line: len(items) > 0, do: func() {
		a.dialog = &askDialog{title: "给 " + p.Name + " 起个名字", text: "只在这台电脑上这样显示。留空就用它原来的名字。", ok: "保存", input: true, value: a.set.Titles[p.Name],
			with: func(s string) {
				if a.set.Titles == nil {
					a.set.Titles = map[string]string{}
				}
				if s = strings.TrimSpace(s); s == "" {
					delete(a.set.Titles, p.Name)
				} else {
					a.set.Titles[p.Name] = s
				}
				a.saveSettings()
			}}
	}})
	last := "还没有连接过"
	if t := a.set.Last[p.Name]; !t.IsZero() {
		last = "上次连接：" + t.Local().Format("2006-01-02 15:04")
	}
	items = append(items, menuItem{label: last, line: true, note: true})
	a.u.menu("more:"+p.Name, a.u.in.x, a.u.in.y+6, 180, items)
}

func (a *app) askPassword() {
	a.dialog = &askDialog{title: "设置访问密码", text: "至少 6 个字。知道它的人，加入你的网络以后就能控制这台电脑，请用难猜的。已经配对的设备不受影响。", ok: "保存", input: true, secret: true, least: 6,
		with: a.setPassword}
}

func (a *app) setPassword(p string) {
	a.do("password", "正在保存…", func() error {
		defer a.lookAtComputer()
		return a.o.Computer.SetPassword(a.ctx, p)
	}, nil)
}

func (a *app) changeNetwork() {
	a.joining, a.code = true, ""
	a.u.focus = "code"
}

func (a *app) joinForm(u *ui, x, y, w float64) float64 {
	top := y
	u.text("加入你的网络", x, y, styleH2, u.ink)
	y += 34
	y += u.para("填协调服务器启动时显示的加入码。每台电脑只需要做一次。", x, y, w, styleText, u.muted) + 18
	u.text("加入码", x, y, styleSmall, u.muted)
	y += 24
	enter := u.edit("code", rect{x, y, w, 42}, &a.code, fieldOpts{placeholder: "http://1.2.3.4:7470#密钥", style: styleMono})
	y += 42 + 16
	busy := a.busy["join"]
	label := "加入"
	if busy != "" {
		label = busy
	}
	bw, ok := u.button("join", label, x, y, buttonOpts{kind: btnPrimary, disabled: busy != "" || strings.TrimSpace(a.code) == ""})
	if (ok || enter) && busy == "" && strings.TrimSpace(a.code) != "" {
		code, again := a.code, a.joining
		a.do("join", "正在连接…", func() error {
			defer a.lookAtComputer()
			return a.o.Computer.Join(a.ctx, code)
		}, func() {
			a.joining = false
			if !again {
				return
			}
			a.connect()
			if a.state.Installed || a.state.Running {
				a.dialog = &askDialog{title: "重新安装这台电脑的主机？", text: "它还在原来的网络里。重新安装以后，新网络里的设备才能连到这台电脑。", ok: "重新安装", cancel: true, do: a.install}
			}
		})
	}
	if a.state.Joined {
		if _, ok := u.button("joinCancel", "取消", x+bw+10, y, buttonOpts{}); ok {
			a.joining = false
		}
	}
	y += btnHeight + 14
	if e := a.errs["join"]; e != "" {
		y += u.para(e, x, y, w, styleText, u.bad) + 14
	}
	y += 20
	u.text("还没有协调服务器？", x, y, styleBold, u.ink)
	y += 28
	y += u.para("找一台两边都能访问到的电脑：云服务器，或者只在家里用时，局域网里常开的一台。在上面运行 remote coord，它会显示加入码。要放行 TCP 和 UDP 的 7470 端口。", x, y, w, styleText, u.muted)
	return y - top
}

func (a *app) install() {
	wake := a.wake
	a.do("host", "正在安装…", func() error {
		defer a.lookAtComputer()
		return a.o.Computer.InstallHost(a.ctx, wake)
	}, nil)
}

func (a *app) askUninstall() {
	a.dialog = &askDialog{title: "停止并取消自启？", text: "以后别的设备就连不上这台电脑了。配对会保留，重新安装后不用再配。", ok: "停止并取消自启", cancel: true,
		do: func() {
			a.do("host", "正在停止…", func() error {
				defer a.lookAtComputer()
				return a.o.Computer.UninstallHost(a.ctx)
			}, nil)
		}}
}

func (a *app) askUnpair(c Paired) {
	a.dialog = &askDialog{title: "取消和 " + c.Name + " 的配对？", text: "它正在进行的连接会断开。要再控制这台电脑，得重新输入 PIN。", ok: "取消配对", cancel: true,
		do: func() {
			a.do("host", "", func() error {
				defer a.lookAtComputer()
				return a.o.Computer.Unpair(a.ctx, c.Key)
			}, nil)
		}}
}
