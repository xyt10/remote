//go:build windows || darwin || desktop

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/clip"
	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
	"github.com/xyt10/remote/internal/testport"
	"github.com/xyt10/remote/internal/wol"
)

// The window needs the main thread, and there can be only one per process.
// It opens only where REMOTE_TEST_WINDOW is set, to the directory for
// pictures of the pages.
var pictureDir = os.Getenv("REMOTE_TEST_WINDOW")

var onMain = make(chan func())

func TestMain(m *testing.M) {
	if pictureDir == "" {
		os.Exit(m.Run())
	}
	go func() { os.Exit(m.Run()) }()
	for f := range onMain {
		f()
	}
}

// testComputer has a host in this process as "the host of this computer".
type testComputer struct {
	t       *testing.T
	dir     string
	mu      sync.Mutex
	control string
	host    *host.Host
	extra   func(*State)
}

func (c *testComputer) State(context.Context) State {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := State{Name: "studio", Joined: c.control != "", Control: c.control}
	if c.host != nil {
		s.Installed, s.Running, s.Password = true, true, c.host.Pairing().HasPassword()
		for _, p := range c.host.PendingPINs() {
			s.Pending = append(s.Pending, Pending{p.Name, p.PIN})
		}
		for _, p := range c.host.Pairing().Clients() {
			s.Clients = append(s.Clients, Paired{p.Name, p.Key.String(), p.PairedAt})
		}
	}
	return s
}

func (c *testComputer) Join(_ context.Context, code string) error {
	if !strings.HasSuffix(code, "#k") {
		return errors.New("密钥不对")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.control = strings.TrimSuffix(code, "#k")
	return nil
}
func (c *testComputer) InstallHost(context.Context, bool) error { return errors.New("没有安装") }
func (c *testComputer) Update(_ context.Context, say func(done, total int64)) error {
	say(50<<20, 100<<20)
	return errors.New("没有更新")
}
func (c *testComputer) UninstallHost(context.Context) error { return nil }
func (c *testComputer) Unpair(_ context.Context, k string) error {
	pk, err := key.ParsePublic(k)
	if err != nil {
		return err
	}
	return c.host.Unpair(pk)
}
func (c *testComputer) SetPassword(_ context.Context, p string) error { return c.host.SetPassword(p) }
func (c *testComputer) Connect(ctx context.Context) (*mesh.Node, error) {
	return mesh.Start(ctx, mesh.Config{ControlURL: c.control, AuthKey: "k", Name: "studio", StateDir: c.dir, Logf: c.t.Logf})
}

type recorder struct {
	mu     sync.Mutex
	events []stream.InputEvent
}

func (r *recorder) Inject(e *stream.InputEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, *e)
}
func (r *recorder) ReleaseAll() {}
func (r *recorder) Close()      {}
func (r *recorder) has(f func(stream.InputEvent) bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if f(e) {
			return true
		}
	}
	return false
}

// driver plays the user.
type driver struct {
	t     *testing.T
	a     *app
	frame chan struct{}
	mu    sync.Mutex
	in    []input
	n     int
}

func (d *driver) hooks() *testHooks {
	return &testHooks{
		start: func(a any) { d.a = a.(*app); close(d.frame) },
		input: func(v any) {
			in := v.(*input)
			d.mu.Lock()
			defer d.mu.Unlock()
			if len(d.in) > 0 {
				*in = d.in[0]
				if len(d.in) > 1 {
					d.in = d.in[1:]
				} else {
					d.in[0].pressed, d.in[0].released, d.in[0].menu, d.in[0].keys, d.in[0].wheel = false, false, false, nil, 0
				}
			}
		},
	}
}

// feed hands out input, one per frame, and waits until all of it was used.
func (d *driver) feed(in ...input) {
	d.mu.Lock()
	d.in = append(d.in, in...)
	d.mu.Unlock()
	for left := 2; left > 1; time.Sleep(10 * time.Millisecond) {
		d.mu.Lock()
		left = len(d.in)
		d.mu.Unlock()
	}
	d.sync(func() {})
	d.sync(func() {})
}

// in runs f in the loop.
func (d *driver) sync(f func()) {
	done := make(chan struct{})
	d.a.post(func() { f(); close(done) })
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		d.t.Fatal("the window hangs")
	}
}

func (d *driver) until(what string, f func() bool) {
	d.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		ok := false
		d.sync(func() { ok = f() })
		if ok {
			return
		}
	}
	d.picture("failed")
	d.t.Fatalf("waited in vain for %s", what)
}

// find looks for text on the screen.
func (d *driver) find(text string) (r rect, ok bool) {
	d.sync(func() {
		ops := d.a.u.last
		for _, exact := range []bool{true, false} {
			for i := len(ops) - 1; i >= 0; i-- {
				if ops[i].kind == opText && (ops[i].s == text || !exact && strings.Contains(ops[i].s, text)) {
					r, ok = ops[i].r, true
					return
				}
			}
		}
	})
	return r, ok
}

func (d *driver) see(text string) rect {
	d.t.Helper()
	last := rect{}
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(60 * time.Millisecond) {
		r, ok := d.find(text)
		if ok && r == last { // it has stopped moving
			return r
		}
		last = r
	}
	d.picture("failed")
	d.t.Fatalf("%q does not show up", text)
	return rect{}
}

func (d *driver) hover(text string) {
	d.t.Helper()
	r := d.see(text)
	d.feed(input{x: r.x + r.w/2, y: r.y + r.h/2})
}

func (d *driver) clickAt(x, y float64) {
	d.feed(input{x: x, y: y}, input{x: x, y: y, pressed: true, down: true}, input{x: x, y: y, released: true}, input{x: x, y: y})
}

func (d *driver) click(text string) {
	d.t.Helper()
	r := d.see(text)
	d.clickAt(r.x+r.w/2, r.y+r.h/2)
}

func (d *driver) key(k ebiten.Key) {
	d.feed(input{keys: []ebiten.Key{k}})
	time.Sleep(150 * time.Millisecond)
}

// real lets go: the window gets what the real mouse and keyboard do.
func (d *driver) real() { d.mu.Lock(); d.in = nil; d.mu.Unlock() }

func (d *driver) picture(name string) *image.RGBA {
	got := make(chan *image.RGBA, 1)
	d.a.post(func() {
		d.a.repaint = true
		d.a.shot = func(s *ebiten.Image) {
			img := image.NewRGBA(s.Bounds())
			s.ReadPixels(img.Pix)
			got <- img
		}
	})
	select {
	case img := <-got:
		d.n++
		f, err := os.Create(filepath.Join(pictureDir, fmt.Sprintf("app-%02d-%s.jpg", d.n, name)))
		if err == nil {
			jpeg.Encode(f, img, &jpeg.Options{Quality: 92})
			f.Close()
		}
		return img
	case <-time.After(20 * time.Second):
		d.t.Fatal("no picture of the window")
		return nil
	}
}

func TestWindow(t *testing.T) {
	if pictureDir == "" {
		t.Skip("REMOTE_TEST_WINDOW is not set")
	}
	os.MkdirAll(pictureDir, 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := testport.Free(t)
	srv := coord.NewServer("k", "")
	srv.Logf = t.Logf
	go srv.ListenAndServe(ctx, addr, "", "")
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := func(name string) *mesh.Node {
		n, err := mesh.Start(ctx, mesh.Config{ControlURL: "http://" + addr, AuthKey: "k", Name: name, StateDir: t.TempDir(), Host: true, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	inj, far := &recorder{}, &testClipboard{}
	files := t.TempDir()
	os.WriteFile(filepath.Join(files, "年终总结.docx"), make([]byte, 48213), 0o644)
	os.WriteFile(filepath.Join(files, "演示.mp4"), make([]byte, 7<<20), 0o644)
	os.Mkdir(filepath.Join(files, "照片"), 0o755)
	t.Setenv("HOME", files)
	t.Setenv("USERPROFILE", files)
	hostNode, hostDir := start("study-pc"), t.TempDir()
	var served chan struct{} // closed when the host has ended
	serve := func(version string) *host.Host {
		hctx, stop := context.WithCancel(ctx)
		h, err := host.New(hostNode, host.Config{
			StateDir: hostDir, FFmpeg: host.FFmpegConfig{Capture: "test", Encoder: "libx264,libx265", GOP: 2 * time.Second},
			Audio: "test", Injector: inj, Logf: t.Logf, Clipboard: far, Version: version, Updated: stop,
			Update: func(_ context.Context, _ io.Reader, say func(done, total int64)) (string, error) {
				say(30<<20, 100<<20)
				time.Sleep(3 * time.Second)
				return "0.9.0", nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		served = make(chan struct{})
		go func(done chan struct{}) { h.Serve(hctx); close(done) }(served)
		return h
	}
	h := serve("0.8.0")

	c := &testComputer{t: t, dir: t.TempDir()}
	d := &driver{t: t, frame: make(chan struct{})}
	end := make(chan struct{})
	ended := make(chan error, 1)
	onMain <- func() {
		ended <- Run(Options{Computer: c, Dir: t.TempDir(), Version: "v0.0.0-test", Logf: t.Logf, Close: end, test: d.hooks(),
			FFmpeg: func() string { return "ffmpeg" }})
	}
	select {
	case <-d.frame:
	case err := <-ended:
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		t.Fatal("no window")
	}
	defer func() {
		close(end)
		select {
		case err := <-ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the window does not close")
		}
	}()

	// Joining the network.
	d.see("加入你的网络")
	d.picture("join")
	d.sync(func() { d.a.code = "http://" + addr + "#x" })
	d.click("加入")
	d.see("密钥不对")
	d.sync(func() { d.a.code = "http://" + addr + "#k" })
	d.click("加入")
	d.see("可以连接")
	d.picture("home")
	c.mu.Lock()
	c.host = h
	c.mu.Unlock()
	other := func(name, os string, online bool) peer {
		return peer{Node: coord.Node{Name: name, OS: os, IP: "100.64.0.9", Online: online, Host: true, Wake: []wol.Addr{{}}}}
	}
	d.sync(func() {
		p := append([]peer{}, d.a.peers...)
		d.a.peers = append(p, other("客厅的 MacBook Pro", "darwin", false), other("workstation-with-a-very-long-name", "windows", false), other("nas", "linux", true))
		d.a.waking["workstation-with-a-very-long-name"] = time.Now()
		d.a.say("已从 本机 发出唤醒信号，正在等它上线。", false)
	})
	d.picture("home-many")
	d.sync(func() { delete(d.a.waking, "workstation-with-a-very-long-name"); d.a.say("", false) })

	// Settings.
	d.click("设置")
	d.see("画面和声音")
	d.picture("settings")
	d.click("1920 × 1080")
	d.picture("settings-menu")
	d.click("1280 × 720")
	d.until("the setting", func() bool { return d.a.set.Res == "1280x720" })
	d.key(ebiten.KeyEscape)

	// Pairing and the picture.
	d.click("study-pc")
	d.see("屏幕上的 PIN")
	d.until("the PIN", func() bool { return len(d.a.state.Pending) == 1 })
	pin := h.PendingPINs()[0].PIN
	wrong := "0000"
	if pin == wrong {
		wrong = "1111"
	}
	d.sync(func() { d.a.dialog.(*pinDialog).pin = wrong })
	d.click("配对")
	d.see("PIN 不对")
	d.picture("pin")
	d.sync(func() { d.a.dialog.(*pinDialog).pin = pin })
	d.click("配对")
	d.until("a picture", func() bool { return d.a.cur != nil && d.a.cur.streamed })
	time.Sleep(time.Second)
	d.feed(input{x: 500, y: 20})
	d.see("断开")
	d.click("统计")
	d.see("路径")
	time.Sleep(1200 * time.Millisecond)
	d.feed(input{x: 500, y: 20})
	time.Sleep(400 * time.Millisecond)
	d.picture("stream")
	d.click("操作")
	swap := "切换窗口"
	if runtime.GOOS == "darwin" {
		swap = "切换应用"
	}
	d.see(swap)
	d.picture("stream-keys")
	d.click(swap)
	d.until("the keys", func() bool {
		return inj.has(func(e stream.InputEvent) bool { return e.Type == stream.InputKey && e.Code == kTab && e.Down })
	})
	if os.Getenv("REMOTE_DESKTOP_TEST") != "" {
		realInput(t, d, inj, far)
	} else {
		if here := host.Rich(d.a.clip); here != nil {
			carryClipboards(t, d, here, far)
		}
		if tool, err := exec.LookPath("xdotool"); err == nil {
			d.real()
			names := map[uint16]string{kCtrl: "Control_L", kAlt: "Alt_L", kShift: "Shift_L", kS: "s", 30: "a"}
			keysAtOnce(t, d, inj, func(e *stream.InputEvent) {
				do := "keyup"
				if e.Down {
					do = "keydown"
				}
				if out, err := exec.Command(tool, do, names[e.Code]).CombinedOutput(); err != nil {
					t.Errorf("xdotool: %v %s", err, out)
				}
			})
		}
	}
	d.feed(input{x: 500, y: 20})
	d.click("画质")
	d.see("均衡")
	d.picture("stream-quality")
	d.click("流畅")
	d.until("less bits", func() bool { return d.a.cur.used.BitrateKbps == 5000 })
	// Another codec, and back.
	if out, _ := exec.Command("ffmpeg", "-hide_banner", "-encoders").Output(); strings.Contains(string(out), " libx265 ") {
		uses := func(name string) {
			d.until(name, func() bool { return strings.HasPrefix(d.a.cur.pic.decoder(), name) && d.a.cur.shown > 5 })
			d.sync(func() { t.Logf("decoder %s, %.1f ms", d.a.cur.pic.decoder(), d.a.cur.pic.took()) })
		}
		choose := func(codec string) { d.sync(func() { d.a.set.Codec = codec; d.a.settingsChanged() }) }
		choose("hevc")
		uses("HEVC")
		d.picture("hevc")
		choose("h264")
		uses("H.264")
		choose("auto")
	}
	d.feed(input{x: 500, y: 20})
	d.click("文件")
	d.see("项。点文件下载")
	d.picture("files")
	d.key(ebiten.KeyEscape)
	d.feed(input{x: 500, y: 20})
	d.click("断开")
	d.see("能控制这台电脑的设备")
	d.sync(func() { d.a.u.theme = darkTheme })
	d.picture("home-dark")
	d.click("设置密码")
	d.see("设置访问密码")
	d.sync(func() { d.a.dialog.(*askDialog).value = "correct horse" })
	d.see("•••••••••••••")
	d.picture("password")
	d.click("保存")
	d.see("已设置")
	if !h.Pairing().HasPassword() {
		t.Error("the host has no password")
	}
	r := d.see("study-pc")
	d.feed(input{x: r.x, y: r.y, menu: true})
	d.click("改名…")
	d.see("给 study-pc 起个名字")
	d.sync(func() { d.a.dialog.(*askDialog).value = "书房" })
	d.click("保存")
	r = d.see("书房")
	d.feed(input{x: r.x, y: r.y, menu: true})
	d.see("上次连接")
	d.picture("card-menu")
	d.key(ebiten.KeyEscape)
	d.click("取消配对")
	d.see("正在进行的连接会断开")
	d.picture("ask")
	d.key(ebiten.KeyEscape)

	// Newer versions, here and there.
	d.sync(func() {
		newestVersion = func(context.Context) (string, error) { return "0.9.0", nil }
		d.a.u.theme = lightTheme
	})
	d.click("设置")
	d.see("画面和声音")
	d.feed(input{x: 560, y: 400, wheel: -50}, input{x: 560, y: 400})
	d.click("检查更新")
	d.see("版本 0.8.0")
	d.picture("updates")
	d.click("全部更新")
	d.see("30%")
	d.picture("updating")
	d.see("正在重新启动")
	<-served
	serve("0.9.0")
	d.see("版本 0.9.0，已是最新")
	d.see("没有更新") // what this computer says
	d.picture("updated")
	d.key(ebiten.KeyEscape)
}

type testClipboard struct {
	mu   sync.Mutex
	seq  uint64
	text string
	more clip.Content
}

func (c *testClipboard) Seq() uint64           { c.mu.Lock(); defer c.mu.Unlock(); return c.seq }
func (c *testClipboard) Read() (string, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.text, nil }
func (c *testClipboard) Write(s string) error  { return c.WriteContent(clip.Content{Text: s}) }
func (c *testClipboard) ReadContent() (clip.Content, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return clip.Content{Text: c.text, Image: c.more.Image, Files: c.more.Files}, nil
}
func (c *testClipboard) WriteContent(v clip.Content) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq, c.text, c.more = c.seq+1, v.Text, v
	return nil
}

// carryClipboards copies a picture and files on either side and looks for
// them on the other.
func carryClipboards(t *testing.T, d *driver, here, far host.RichClipboard) {
	arrives := func(what string, on host.RichClipboard, ok func(clip.Content) bool) {
		t.Helper()
		var c clip.Content
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if c, _ = on.ReadContent(); ok(c) {
				return
			}
		}
		t.Errorf("%s did not arrive; there is %q %q and a picture of %d bytes", what, c.Text, c.Files, len(c.Image))
		d.picture("clipboard-failed")
	}
	pic := func(w int) []byte {
		var b bytes.Buffer
		png.Encode(&b, image.NewGray(image.Rect(0, 0, w, 40)))
		return b.Bytes()
	}
	wide := func(w int) func(clip.Content) bool {
		return func(c clip.Content) bool {
			p, err := png.DecodeConfig(bytes.NewReader(c.Image))
			return err == nil && p.Width == w
		}
	}
	dir := t.TempDir()
	file := func(name string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(name), 0o644)
		return p
	}
	holds := func(name string) func(clip.Content) bool {
		return func(c clip.Content) bool {
			if len(c.Files) != 1 || strings.HasPrefix(c.Files[0], dir) {
				return false
			}
			b, _ := os.ReadFile(c.Files[0])
			return string(b) == name && filepath.Base(c.Files[0]) == name
		}
	}
	far.WriteContent(clip.Content{Image: pic(70)})
	arrives("the host's picture", here, wide(70))
	here.WriteContent(clip.Content{Image: pic(80)})
	arrives("this computer's picture", far, wide(80))
	far.WriteContent(clip.Content{Files: []string{file("主机的 文件.txt")}})
	arrives("the host's file", here, holds("主机的 文件.txt"))
	d.see("可以粘贴了")
	d.picture("clipboard")
	here.WriteContent(clip.Content{Files: []string{file("本机的 文件.txt")}})
	arrives("this computer's file", far, holds("本机的 文件.txt"))
	here.Write("")
}

// keysAtOnce presses keys together while the window is busy, so that it learns
// of all of them in the same frame. A slow computer does that by itself.
func keysAtOnce(t *testing.T, d *driver, rec *recorder, inject func(*stream.InputEvent)) {
	press := func(codes ...uint16) {
		for _, down := range []bool{true, false} {
			d.sync(func() { // the window waits for this
				for _, c := range codes {
					inject(&stream.InputEvent{Type: stream.InputKey, Code: c, Down: down})
				}
				time.Sleep(100 * time.Millisecond)
			})
			time.Sleep(200 * time.Millisecond)
			slices.Reverse(codes)
		}
	}
	shown := func() (on bool) { d.sync(func() { on = d.a.cur.show }); return on }
	was := shown()
	press(kCtrl, kAlt, kShift, kS)
	if shown() == was {
		t.Error("a shortcut in one go did nothing")
	}
	if press(kCtrl, kAlt, kShift, kS); shown() != was {
		t.Error("a shortcut in one go did nothing the second time")
	}
	rec.clear()
	press(kShift, 30)
	var got []string
	rec.mu.Lock()
	for _, e := range rec.events {
		if e.Type == stream.InputKey {
			got = append(got, fmt.Sprint(e.Code, e.Down))
		}
	}
	rec.mu.Unlock()
	if want := []string{"42 true", "30 true", "30 false", "42 false"}; !slices.Equal(got, want) {
		t.Errorf("Shift+A in one go: %q", got)
	}
}

// realInput moves the real mouse and types on the real keyboard of this
// computer, and looks at what arrives at the host. While it is there, the
// clipboards and how fast pictures come out are checked too.
func realInput(t *testing.T, d *driver, rec *recorder, far *testClipboard) {
	in := host.SystemInjector(host.InjectorOptions{Logf: t.Logf})
	defer in.Close()
	defer in.ReleaseAll()
	d.real()
	// at gives a place in the window as the system's pointer coordinates.
	at := func(fx, fy float64) (x, y int32) {
		d.sync(func() {
			wx, wy := ebiten.WindowPosition()
			if ebiten.IsFullscreen() {
				wx, wy = 0, 0
			}
			mw, mh := ebiten.Monitor().Size()
			x = int32((float64(wx) + d.a.u.w*fx) / float64(mw) * 65535)
			y = int32((float64(wy) + d.a.u.h*fy) / float64(mh) * 65535)
		})
		return x, y
	}
	move := func(fx, fy float64) {
		x, y := at(fx, fy)
		in.Inject(&stream.InputEvent{Type: stream.InputMouseAbs, X: x, Y: y})
		time.Sleep(100 * time.Millisecond)
	}
	click := func(fx, fy float64) {
		move(fx, fy)
		for _, down := range []bool{true, false} {
			in.Inject(&stream.InputEvent{Type: stream.InputMouseBtn, Down: down})
			time.Sleep(100 * time.Millisecond)
		}
	}
	keys := func(codes ...uint16) {
		for _, c := range codes {
			in.Inject(&stream.InputEvent{Type: stream.InputKey, Code: c, Down: true})
			time.Sleep(60 * time.Millisecond)
		}
		for i := len(codes) - 1; i >= 0; i-- {
			in.Inject(&stream.InputEvent{Type: stream.InputKey, Code: codes[i]})
			time.Sleep(60 * time.Millisecond)
		}
	}
	arrived := func(what string, f func(e stream.InputEvent) bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
			if rec.has(f) {
				return
			}
		}
		rec.mu.Lock()
		n := len(rec.events)
		t.Errorf("%s did not arrive; the last events: %+v", what, rec.events[max(0, n-6):])
		rec.mu.Unlock()
		d.picture("real-failed")
		realPicture(t, what)
		d.sync(func() { t.Log(systemKeysSeen()) })
	}
	key := func(what string, code uint16, press ...uint16) {
		t.Helper()
		rec.clear()
		keys(press...)
		arrived(what, func(e stream.InputEvent) bool { return e.Type == stream.InputKey && e.Code == code && e.Down })
		arrived("the end of "+what, func(e stream.InputEvent) bool { return e.Type == stream.InputKey && e.Code == code && !e.Down })
	}
	focused := func() (ok bool) { d.sync(func() { ok = ebiten.IsFocused() }); return ok }
	d.sync(func() {
		w, h := ebiten.WindowSize()
		x, y := ebiten.WindowPosition()
		t.Logf("window %dx%d at %d,%d, scale %v, focused %v, sound %v, decoder %s, decoding %.1f ms, shown %d, stats %+v",
			w, h, x, y, d.a.scale, ebiten.IsFocused(), d.a.cur.sound != nil, d.a.cur.pic.decoder(), d.a.cur.pic.took(), d.a.cur.fps, d.a.cur.stats)
	})

	d.sync(watchSystemKeys)
	if runtime.GOOS == "darwin" {
		// On a small screen the system moves the window out from under the
		// menu bar, and WindowPosition does not know.
		d.sync(func() { x, _ := ebiten.WindowPosition(); ebiten.SetWindowPosition(x, 80) })
		time.Sleep(500 * time.Millisecond)
	}
	// Not in the middle, where the system may have a question of its own.
	const px, py = .2, .75
	click(px, py)
	if !focused() {
		t.Error("a click does not give the window the keyboard")
		realPicture(t, "no-focus")
	}
	var wantX, wantY float64
	d.sync(func() {
		u := d.a.u
		pic := fit(rect{0, 0, u.w, u.h}, 1280, 720)
		wantX, wantY = (u.w*px-pic.x)/pic.w*65535, (u.h*py-pic.y)/pic.h*65535
	})
	rec.clear()
	click(px, py)
	near := func(v int32, want float64) bool { return math.Abs(float64(v)-want) < 400 }
	arrived("the pointer", func(e stream.InputEvent) bool {
		return e.Type == stream.InputMouseAbs && near(e.X, wantX) && near(e.Y, wantY)
	})
	arrived("a click", func(e stream.InputEvent) bool { return e.Type == stream.InputMouseBtn && e.Button == 0 && !e.Down })
	in.Inject(&stream.InputEvent{Type: stream.InputScroll, Y: -120})
	arrived("the wheel", func(e stream.InputEvent) bool { return e.Type == stream.InputScroll && e.Y < 0 })
	key("a letter", 30, 30)
	key("Shift", kShift, kShift, 30)
	key("F5", 63, 63)

	if d.a.clip != nil {
		far.Write("来自主机 ✓")
		for end := time.Now().Add(8 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if s, _ := d.a.clip.Read(); s == "来自主机 ✓" {
				break
			}
			if time.Now().After(end) {
				t.Error("the host's clipboard did not arrive")
				break
			}
		}
		d.a.clip.Write("来自本机 ✓")
		for end := time.Now().Add(8 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if s, _ := far.Read(); s == "来自本机 ✓" {
				break
			}
			if time.Now().After(end) {
				t.Error("this computer's clipboard did not arrive")
				break
			}
		}
		if here := host.Rich(d.a.clip); here != nil {
			carryClipboards(t, d, here, far)
		}
	}

	keysAtOnce(t, d, rec, in.Inject)

	// Full screen: also the keys that the system keeps for itself.
	keys(kCtrl, kAlt, kShift, kX)
	d.until("full screen", func() bool { return ebiten.IsFullscreen() })
	time.Sleep(1500 * time.Millisecond)
	d.picture("real-full")
	click(px, py)
	d.sync(func() { checkSystemKeys(t, false) })
	key("the Windows key", kMeta, kMeta)
	key("Alt+Tab", kTab, kAlt, kTab)
	key("Command Tab", kTab, kMeta, kTab)
	key("Command Space", kSpace, kMeta, kSpace)
	time.Sleep(500 * time.Millisecond)
	if !focused() {
		t.Error("the system took a key for itself")
	}
	keys(kCtrl, kAlt, kShift, kX)
	d.until("a window again", func() bool { return !ebiten.IsFullscreen() })
	time.Sleep(1500 * time.Millisecond)

	d.sync(func() { checkSystemKeys(t, true) })

	// Game mouse.
	keys(kCtrl, kAlt, kShift, kM)
	d.until("the game mouse", func() bool { return d.a.cur.input.rel })
	click(px, py)
	d.sync(func() {
		x, y := ebiten.WindowPosition()
		cx, cy := ebiten.CursorPosition()
		t.Logf("game mouse: window at %d,%d, pointer in it at %d,%d, focused %v, dialog %v, streamed %v, locked %v",
			x, y, cx, cy, ebiten.IsFocused(), d.a.dialog != nil, d.a.cur.streamed, d.a.cur.input.captured)
	})
	d.until("the locked pointer", func() bool { return d.a.cur.input.captured })
	time.Sleep(300 * time.Millisecond)
	in.Inject(&stream.InputEvent{Type: stream.InputMouseRel, X: 20, Y: 5})
	time.Sleep(300 * time.Millisecond)
	rec.clear()
	for range 10 {
		in.Inject(&stream.InputEvent{Type: stream.InputMouseRel, X: 20, Y: 5})
		time.Sleep(20 * time.Millisecond)
	}
	arrived("a movement", func(e stream.InputEvent) bool { return e.Type == stream.InputMouseRel && e.X > 0 })
	time.Sleep(200 * time.Millisecond)
	rec.mu.Lock()
	sx, sy := 0, 0
	for _, e := range rec.events {
		if e.Type == stream.InputMouseRel {
			sx, sy = sx+int(e.X), sy+int(e.Y)
		}
	}
	rec.mu.Unlock()
	t.Logf("moved the mouse by 200, 50; the host was told %d, %d", sx, sy)
	if sx < 100 || sx > 800 || sy < 20 || sy > 200 { // the system may speed it up
		t.Error("the pointer jumped")
	}
	keys(kCtrl, kAlt, kShift, kM)
	d.until("the free pointer", func() bool { return !d.a.cur.input.captured && !d.a.cur.input.rel })
	d.sync(func() { checkSystemKeys(t, true) })
	d.picture("real")
}

// realPicture takes one of the whole screen, to see what is in the way.
func realPicture(t *testing.T, name string) {
	if runtime.GOOS != "darwin" {
		return
	}
	p := filepath.Join(pictureDir, "screen-"+strings.ReplaceAll(name, " ", "-")+".jpg")
	if out, err := exec.Command("screencapture", "-x", "-t", "jpg", p).CombinedOutput(); err != nil {
		t.Logf("screencapture: %v %s", err, out)
	}
}

func (r *recorder) clear() { r.mu.Lock(); r.events = nil; r.mu.Unlock() }

func TestAdapter(t *testing.T) {
	var a adapter
	now := time.Unix(0, 0)
	run := func(seconds, lost int) (changes int) {
		for range seconds {
			now = now.Add(time.Second)
			if a.second(client.Stats{Lost: lost}, 20000, now) {
				changes++
			}
		}
		return changes
	}
	if run(100, 0) != 0 || a.kbps != 0 {
		t.Errorf("changed without a reason: %+v", a)
	}
	if run(3, 1) != 1 || a.kbps != 12000 {
		t.Errorf("trouble: %+v", a)
	}
	if n := run(60, 3); n < 4 || a.kbps != leastKbps {
		t.Errorf("a lot of trouble: %d changes, %+v", n, a)
	}
	if run(3000, 0); a.kbps != 0 {
		t.Errorf("all is well again: %+v", a)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"a.txt": "a.txt", "../../etc/passwd": "passwd", `C:\x\y.exe`: "y.exe", "a:b?.txt": "a_b_.txt", "..": "下载", "": "下载"} {
		if got := safeName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
