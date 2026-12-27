//go:build windows || darwin || desktop

package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/update"
)

// updates is what is known about newer versions, here and on the other
// computers. It lives longer than its dialog, and so do running updates.
type updates struct {
	latest string
	err    string // why latest is not known
	asking bool
	this   updateState
	hosts  map[string]*updateState // by key
}

type updateState struct {
	version string
	busy    string // what is going on
	err     string
	unknown bool // no version to be had
}

const releasesPage = "https://github.com/xyt10/remote/releases/latest"

// newestVersion and backAgain are changed by tests.
var (
	newestVersion = update.Latest
	backAgain     = 2 * time.Minute
)

// askUpdates looks for the newest version, and for that of every computer.
// Nothing asks GitHub unless the user opens this.
func (a *app) askUpdates() {
	a.dialog = &updateDialog{}
	s := &a.updates
	if s.hosts == nil {
		s.hosts = map[string]*updateState{}
	}
	s.this.version = strings.TrimPrefix(a.o.Version, "v")
	if !s.asking {
		s.asking, s.err = true, ""
		go func() {
			v, err := newestVersion(a.ctx)
			a.post(func() {
				s.asking = false
				if err != nil {
					s.err = err.Error()
				} else {
					s.latest = v
				}
			})
		}()
	}
	for _, p := range a.peers {
		h := s.hosts[p.Key.String()]
		if !p.Online || a.isThis(p) || h != nil && h.busy != "" {
			continue
		}
		a.askVersion(p.Key.String())
	}
}

// isThis tells whether p is the host on this computer.
func (a *app) isThis(p peer) bool { return a.state != nil && a.state.Key == p.Key.String() }

func (a *app) askVersion(key string) {
	h, cl := &updateState{busy: "正在询问版本…"}, a.cl
	a.updates.hosts[key] = h
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		v, err := cl.HostVersion(ctx, key)
		a.post(func() {
			h.busy, h.version = "", v
			if err != nil {
				h.err, h.unknown = explain(err.Error()), true
			}
		})
	}()
}

func percent(what string, done, total int64) string {
	if total <= 0 {
		return what + "…"
	}
	if done >= total {
		return "正在安装…"
	}
	return fmt.Sprintf("%s %d%%", what, done*100/total)
}

// updateHost has another computer update itself, and waits until it is
// back with the new version.
func (a *app) updateHost(key string) {
	h, cl := a.updates.hosts[key], a.cl
	h.busy, h.err = "正在下载…", ""
	go func() {
		v, err := cl.UpdateHost(a.ctx, key, func(done, total int64) {
			a.post(func() { h.busy = percent("正在下载", done, total) })
		})
		if err == nil {
			a.post(func() { h.busy = "正在重新启动…" })
			err = errors.New("装好了 " + v + "，但它还没有回来。请过一会儿再看。")
			for end := time.Now().Add(backAgain); time.Now().Before(end) && a.ctx.Err() == nil; {
				time.Sleep(time.Second)
				ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
				now, aerr := cl.HostVersion(ctx, key)
				cancel()
				if aerr == nil && now == v {
					err = nil
					break
				}
			}
		}
		a.post(func() {
			h.busy = ""
			if err != nil {
				h.err = explain(err.Error())
			} else {
				h.version = v
			}
		})
	}()
}

// updateThis updates this computer; the window starts again then.
func (a *app) updateThis() {
	h := &a.updates.this
	h.busy, h.err = "正在下载…", ""
	go func() {
		err := a.o.Computer.Update(a.ctx, func(done, total int64) {
			a.post(func() { h.busy = percent("正在下载", done, total) })
		})
		a.post(func() {
			h.busy = ""
			switch {
			case err != nil:
				h.err = explain(err.Error())
			default:
				h.busy = "正在重新启动…"
				a.closing = true
			}
		})
	}()
}

func (s *updates) old(h *updateState) bool {
	return s.latest != "" && !h.unknown && h.busy == "" && update.Newer(s.latest, h.version)
}

// updateDialog lists the computers with their versions.
type updateDialog struct {
	all bool // this computer, too, once the others are done
}

func (d *updateDialog) draw(a *app, u *ui) bool {
	s := &a.updates
	type row struct {
		id, name string
		h        *updateState
		do       func()
	}
	rows := []row{{"this", "这台电脑", &s.this, a.updateThis}}
	away := 0
	for _, p := range a.peers {
		if a.isThis(p) {
			continue
		}
		key := p.Key.String()
		h := s.hosts[key]
		if h == nil && p.Online && a.cl != nil {
			a.askVersion(key) // it has just come
			h = s.hosts[key]
		}
		if h == nil || !p.Online && h.busy == "" {
			away++
			continue
		}
		rows = append(rows, row{key, a.title(p.Name), h, func() { a.updateHost(key) }})
	}
	busy, waiting := false, 0
	for i, r := range rows {
		busy = busy || i > 0 && r.h.busy != ""
		if s.old(r.h) {
			waiting++
		}
	}
	if d.all && !busy {
		// This one is last: its window goes away for a moment.
		d.all = false
		if s.old(&s.this) {
			a.updateThis()
		}
	}

	const w = 580
	tw := min(w, u.w-32) - 56
	r := panel(u, w, 470)
	x, y := r.x+28, r.y+24
	open := true
	u.text("更新", x, y, styleH2, u.ink)
	if u.buttonIn("updates.close", "", rect{r.x + r.w - 58, y - 2, btnHeight, btnHeight}, buttonOpts{kind: btnQuiet, icon: "close"}) || u.key(ebiten.KeyEscape) {
		open = false
	}
	y += 40
	switch {
	case s.asking:
		u.text("正在 GitHub 上查看最新版本…", x, y, styleText, u.muted)
	case s.err != "":
		y += u.para("没能查到最新版本："+s.err, x, y, tw, styleText, u.bad) + 2
		if _, ok := u.linkText("updates.page", "打开下载页", x, y, styleText); ok {
			a.o.OpenURL(releasesPage)
		}
	case s.latest != "" && waiting == 0 && !busy && s.this.busy == "":
		u.text("最新版本是 "+s.latest+"，没有要更新的。", x, y, styleText, u.muted)
	default:
		u.text("最新版本是 "+s.latest+"。更新时，那台电脑会断开一小会儿。", x, y, styleText, u.muted)
	}
	y += 40
	foot := r.y + r.h - 26 - btnHeight
	u.scrollArea("updates", rect{r.x, y, r.w, foot - 16 - y}, func(c rect) float64 {
		y := c.y
		for _, row := range rows {
			u.fill(rect{x, y, tw, 1.5}, 0, u.line)
			right := x + tw
			if s.old(row.h) {
				bw := u.buttonWidth("更新", buttonOpts{})
				right -= bw
				if _, ok := u.button("update:"+row.id, "更新", right, y+11, buttonOpts{disabled: d.all}); ok {
					row.do()
				}
				right -= 14
			}
			u.textIn(row.name, rect{x, y + 9, right - x, 24}, styleBold, u.ink)
			say, col := "版本 "+row.h.version, u.muted
			switch {
			case row.h.busy != "":
				say = row.h.busy
			case row.h.err != "":
				say, col = row.h.err, u.bad
				if row.h.unknown {
					col = u.muted
				}
			case s.latest != "" && !update.Newer(s.latest, row.h.version):
				say += "，已是最新"
			}
			y += 33 + u.para(say, x, y+33, right-x, styleSmall, col) + 11
		}
		if away > 0 {
			y += 6 + u.para(fmt.Sprintf("另有 %d 台不在线，等它们上线后再来更新。", away), x, y+6, tw, styleSmall, u.muted)
		}
		return y - c.y
	})
	bw := u.buttonWidth("全部更新", buttonOpts{kind: btnPrimary})
	if _, ok := u.button("updates.all", "全部更新", r.x+r.w-28-bw, foot, buttonOpts{kind: btnPrimary, disabled: waiting == 0 || d.all}); ok {
		for _, row := range rows[1:] {
			if s.old(row.h) {
				row.do()
			}
		}
		d.all = true
	}
	return open
}
