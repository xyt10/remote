//go:build windows || darwin || desktop

package app

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/stream"
)

// uploads send files to hosts, one after another.
type uploads struct {
	queue   []upload
	running bool
}

type upload struct {
	to        hostRef
	dir, path string
}

// hostRef names another computer.
type hostRef struct{ key, name string }

func (a *app) upload(to hostRef, dir string, paths []string) {
	for _, p := range paths {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			a.toast(filepath.Base(p)+" 是文件夹，请先压缩成一个文件再传", 4*time.Second)
			continue
		}
		a.files.queue = append(a.files.queue, upload{to, dir, p})
	}
	a.nextUpload()
}

func (a *app) nextUpload() {
	if a.files.running || len(a.files.queue) == 0 {
		return
	}
	a.files.running = true
	up := a.files.queue[0]
	a.files.queue = a.files.queue[1:]
	base := filepath.Base(up.path)
	go func() {
		res, err := a.put(up, base)
		a.post(func() {
			a.files.running = false
			switch {
			case err != nil:
				a.fileNews("上传 "+base+" 失败："+err.Error(), 6*time.Second)
			default:
				a.fileNews("已上传到主机："+res.Path, 4*time.Second)
				if b := a.browsers[up.to.name]; b != nil && b.cur != nil {
					b.load(b.cur.Path, "")
				}
			}
			a.nextUpload()
		})
	}()
}

func (a *app) put(up upload, base string) (*stream.Msg, error) {
	f, err := os.Open(up.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return a.cl.Put(a.ctx, up.to.key, up.dir, base, st.Size(), &progress{a: a, r: f, size: st.Size(), say: "上传 " + base})
}

// progress reports how far a copy has come.
type progress struct {
	a          *app
	r          io.Reader
	w          io.Writer
	done, size int64
	say        string
	last       time.Time
}

func (p *progress) note(n int) {
	p.done += int64(n)
	if now := time.Now(); now.Sub(p.last) > 150*time.Millisecond {
		p.last = now
		s := fmt.Sprintf("%s：%d%%", p.say, p.done*100/max(p.size, 1))
		p.a.post(func() { p.a.fileNews(s, 4*time.Second) })
	}
}
func (p *progress) Read(b []byte) (int, error)  { n, err := p.r.Read(b); p.note(n); return n, err }
func (p *progress) Write(b []byte) (int, error) { n, err := p.w.Write(b); p.note(n); return n, err }

// fileNews shows up in the file window if that is open, else as a toast.
func (a *app) fileNews(s string, d time.Duration) {
	if b, ok := a.dialog.(*fileBrowser); ok {
		b.status = s
		return
	}
	a.toast(s, d)
}

// dropped takes files that were dropped on the window.
func (a *app) dropped(to hostRef, allowed bool) {
	files := ebiten.DroppedFiles()
	if files == nil {
		return
	}
	entries, _ := fs.ReadDir(files, ".")
	var paths []string
	for _, e := range entries {
		if p, ok := e.(ebiten.AbsPather); ok {
			paths = append(paths, p.AbsPath())
		}
	}
	if len(paths) == 0 {
		return
	}
	if !allowed {
		a.toast("这台主机不能收文件", 3*time.Second)
		return
	}
	dir := ""
	if b, ok := a.dialog.(*fileBrowser); ok {
		dir = b.dir()
	}
	a.upload(to, dir, paths)
}

// fileBrowser shows the files of a host.
type fileBrowser struct {
	a      *app
	host   hostRef
	cur    *stream.Msg
	status string
	seq    int
}

func (a *app) browse(h hostRef) {
	if a.cur != nil {
		a.cur.input.release()
	}
	b := a.browsers[h.name]
	if b == nil || b.host != h {
		b = &fileBrowser{a: a, host: h}
		a.browsers[h.name] = b
	}
	a.dialog = b
	if b.cur == nil {
		b.load("", "")
	}
}

// dir is where uploads go; the list of drives is no place for them.
func (b *fileBrowser) dir() string {
	if b.cur == nil || b.cur.Path == "/" && b.drives() {
		return ""
	}
	return b.cur.Path
}

func (b *fileBrowser) drives() bool {
	return b.cur != nil && b.cur.Parent == "" && b.cur.Path == "/" && len(b.cur.Entries) > 0 && strings.HasSuffix(b.cur.Entries[0].Name, `:\`)
}

func (b *fileBrowser) load(path, name string) {
	b.seq++
	seq := b.seq
	b.status = "正在读取…"
	a := b.a
	go func() {
		res, err := a.cl.List(a.ctx, b.host.key, path, name)
		a.post(func() {
			if seq != b.seq {
				return
			}
			if err != nil {
				b.status = "无法打开：" + explain(err.Error())
				return
			}
			if b.cur == nil || b.cur.Path != res.Path {
				delete(a.u.scrolls, "files")
			}
			b.cur = res
			b.status = fmt.Sprintf("%d 项。点文件下载；把文件拖到窗口里上传。", len(res.Entries))
		})
	}()
}

func (b *fileBrowser) download(e stream.FileEntry) {
	a, path, host := b.a, b.cur.Path, b.host.key
	b.status = "正在下载 " + e.Name + "…"
	go func() {
		dir := downloadsDir()
		var final, part string
		var f *os.File
		err := a.cl.Get(a.ctx, host, path, e.Name, func(name string, size int64) (io.Writer, error) {
			var err error
			final = freeName(filepath.Join(dir, safeName(name)))
			part = final + ".part"
			if f, err = os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err != nil {
				return nil, err
			}
			return &progress{a: a, w: f, size: size, say: "下载 " + e.Name}, nil
		})
		if f != nil {
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil {
				err = os.Rename(part, final)
			}
			if err != nil {
				os.Remove(part)
			}
		}
		a.post(func() {
			if err != nil {
				a.fileNews("下载 "+e.Name+" 失败："+explain(err.Error()), 6*time.Second)
				return
			}
			a.fileNews("已下载到 "+final, 5*time.Second)
		})
	}()
}

// safeName keeps a name from the host from leading anywhere else.
func safeName(s string) string {
	s = s[strings.LastIndexAny(s, `/\`)+1:]
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if s = strings.TrimRight(s, ". "); s == "" {
		return "下载"
	}
	return s
}

// freeName adds a number if there is such a file already.
func freeName(p string) string {
	ext := filepath.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	taken := func(p string) bool {
		_, err := os.Lstat(p)
		_, err2 := os.Lstat(p + ".part")
		return err == nil || err2 == nil
	}
	for i := 1; taken(p); i++ {
		p = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	return p
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func (b *fileBrowser) draw(a *app, u *ui) bool {
	a.dropped(b.host, true)
	r := panel(u, 780, 620)
	x, w := r.x+24, r.w-48
	y := r.y + 20
	open := true
	u.textIn(a.title(b.host.name)+" 上的文件", rect{x, y, w - 200, btnHeight}, styleH3, u.ink)
	cw := u.buttonWidth("关闭", buttonOpts{})
	if _, ok := u.button("files.close", "关闭", x+w-cw, y, buttonOpts{}); ok || u.key(ebiten.KeyEscape) {
		open = false
	}
	uw := u.buttonWidth("上传到这里", buttonOpts{kind: btnPrimary})
	if _, ok := u.button("files.up", "上传到这里", x+w-cw-10-uw, y, buttonOpts{kind: btnPrimary}); ok {
		dir := b.dir()
		go func() {
			paths, err := pickFiles("选择要上传的文件")
			a.post(func() {
				if err != nil {
					b.status = "打不开选择文件的窗口，请把文件拖进来：" + err.Error()
				} else if len(paths) > 0 {
					a.upload(b.host, dir, paths)
				}
			})
		}()
	}
	y += btnHeight + 14
	up := b.cur != nil && b.cur.Parent != ""
	if u.buttonIn("files.parent", "", rect{x, y, btnHeight, btnHeight}, buttonOpts{icon: "up", disabled: !up}) {
		b.load(b.cur.Parent, "")
	}
	if u.buttonIn("files.home", "", rect{x + 46, y, btnHeight, btnHeight}, buttonOpts{icon: "home"}) {
		b.load("", "")
	}
	where := ""
	if b.cur != nil {
		if where = b.cur.Path; b.drives() {
			where = "此电脑"
		}
	}
	u.textIn(cutLeft(where, w-110, styleMono), rect{x + 98, y, w - 98, btnHeight}, styleMono, u.muted)
	y += btnHeight + 12
	list := rect{r.x + 12, y, r.w - 24, r.y + r.h - y - 44}
	u.fill(rect{list.x, y - 1, list.w, 1.5}, 0, u.line)
	u.fill(rect{list.x, list.y + list.h, list.w, 1.5}, 0, u.line)
	const rowH = 38
	u.scrollArea("files", list, func(c rect) float64 {
		if b.cur == nil {
			return 0
		}
		dates := list.w > 560
		for i, e := range b.cur.Entries {
			row := rect{c.x, c.y + float64(i)*rowH, c.w - 10, rowH}
			if row.y+rowH < list.y || row.y > list.y+list.h {
				continue
			}
			hover, clicked := u.click("file:"+e.Name, row, true)
			if hover {
				u.fill(row, 7, alpha(u.ink, .07))
			}
			icon, col := "file", u.muted
			if e.Dir {
				icon, col = "folder", u.link
			}
			u.icon(icon, rect{row.x + 12, row.y + 10, 18, 18}, col)
			right := row.x + row.w - 12
			if dates && e.MTime > 0 {
				when := time.Unix(e.MTime, 0).Format("2006-01-02 15:04")
				u.textIn(when, rect{right - 122, row.y, 124, rowH}, styleSmall, u.muted)
				right -= 140
			}
			if !e.Dir {
				s := sizeText(e.Size)
				sw := measure(s, styleSmall)
				u.textIn(s, rect{right - sw, row.y, sw + 1, rowH}, styleSmall, u.muted)
			}
			right -= 90
			u.textIn(e.Name, rect{row.x + 42, row.y, right - row.x - 42, rowH}, styleText, u.ink)
			u.ring("file:"+e.Name, row.inset(1), 7)
			if clicked {
				if e.Dir {
					b.load(b.cur.Path, e.Name)
				} else {
					b.download(e)
				}
			}
		}
		return float64(len(b.cur.Entries)) * rowH
	})
	u.textIn(b.status, rect{x, r.y + r.h - 42, w, 40}, styleSmall, u.muted)
	return open
}

// cutLeft shortens a path from the left: the current folder stays visible.
func cutLeft(s string, w float64, st style) string {
	if measure(s, st) <= w {
		return s
	}
	for s != "" && measure("…"+s, st) > w {
		s = s[nextRune(s, 0):]
	}
	return "…" + s
}
