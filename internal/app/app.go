//go:build windows || darwin || desktop

package app

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/decode"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
)

// Available tells whether this program has a window of its own.
const Available = true

//go:embed files/icon.png
var iconPNG []byte

// settings are kept between runs.
type settings struct {
	Res      string         `json:"res"` // "0x0": like the host's
	FPS      string         `json:"fps"`
	Bitrate  int            `json:"bitrate"` // Mbps
	Codec    string         `json:"codec"`
	Rev      int            `json:"rev"` // of these settings: 0 is from before there was "auto"
	Audio    bool           `json:"audio"`
	RelMouse bool           `json:"relmouse"`
	Fixed    bool           `json:"fixed"`              // no adapting of the bit rate
	LockEnd  bool           `json:"lockend"`            // lock the host when done
	Privacy  bool           `json:"privacy"`            // black out the host's screen from the start
	Displays map[string]int `json:"displays,omitempty"` // by host
	Window   [2]int         `json:"window,omitempty"`

	Titles map[string]string    `json:"titles,omitempty"` // names the user gave, by host
	Last   map[string]time.Time `json:"last,omitempty"`   // connected, by host
}

func (s settings) video() stream.VideoParams {
	v := stream.VideoParams{Codec: s.Codec, BitrateKbps: s.Bitrate * 1000, Quality: 80}
	fmt.Sscanf(s.Res, "%dx%d", &v.Width, &v.Height)
	fmt.Sscan(s.FPS, &v.FPS)
	return v
}

// codecs are those to ask a host for, the best first, with commas.
func (a *app) codecs() string {
	var list []string
	switch a.set.Codec {
	case "auto":
		list = append(slices.Clone(a.fast), "h264", "jpeg")
	case "hevc", "av1":
		list = []string{a.set.Codec, "h264", "jpeg"}
	default:
		return a.set.Codec
	}
	return strings.Join(slices.DeleteFunc(list, func(c string) bool { return a.failed[c] }), ",")
}

type peer struct {
	coord.Node
	path mesh.PathInfo
}

type app struct {
	o      Options
	ctx    context.Context
	cancel context.CancelFunc
	u      *ui
	posts  chan func() // to be run by the loop
	set    settings
	fast   []string        // codecs beyond H.264 that this computer decodes with ease
	failed map[string]bool // codecs that it could not decode after all
	clip   host.Clipboard

	// This computer.
	state   *State
	wake    bool
	joining bool
	code    string
	busy    map[string]string // what is going on, by button
	errs    map[string]string // what went wrong, by place

	// The network.
	leave   context.CancelFunc
	node    *mesh.Node
	cl      *client.Client
	netErr  string
	online  bool
	self    coord.Node
	peers   []peer
	waking  map[string]time.Time
	note    string
	noteBad bool

	views  []*view
	cur    *view // nil: the home page
	dialog dialog

	toastText  string
	toastUntil time.Time

	scale    float64
	size     image.Point
	repaint  bool
	frames   chan struct{} // a new picture is there
	fpsMode  int
	closing  bool
	running  bool
	shot     func(*ebiten.Image) // takes a picture of the next frame
	files    uploads
	browsers map[string]*fileBrowser // by host
	updates  updates
}

// dialog lies over the page. draw returns false when it is done.
type dialog interface{ draw(a *app, u *ui) bool }

// Run shows the window until it is closed. It must be called on the main
// thread, once.
func Run(o Options) error {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.OpenURL == nil {
		o.OpenURL = func(string) {}
	}
	if err := loadFonts(); err != nil {
		return err
	}
	a := &app{o: o, u: newUI(), posts: make(chan func(), 1024), wake: true, frames: make(chan struct{}, 1),
		busy: map[string]string{}, errs: map[string]string{}, waking: map[string]time.Time{}, browsers: map[string]*fileBrowser{}, scale: 1, repaint: true,
		set: settings{Res: "1920x1080", FPS: "60", Bitrate: 20, Codec: "auto", Audio: true}}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	defer a.cancel()
	if b, err := os.ReadFile(a.settingsPath()); err == nil {
		json.Unmarshal(b, &a.set)
		if a.set.Rev < 1 && a.set.Codec == "h264" {
			a.set.Codec = "auto" // H.264 was what everybody had, not a choice
		}
	}
	a.set.Rev = 1
	go func() {
		fast := decode.Hardware()
		o.Logf("app: the graphics card decodes, apart from H.264: %v", fast)
		a.post(func() { a.fast = fast; a.applyVideo() })
	}()
	if a.clip = host.SystemClipboard(); a.clip != nil {
		a.u.readClipboard = func() string { s, _ := a.clip.Read(); return s }
		a.u.writeClipboard = func(s string) { a.clip.Write(s) }
	}
	a.u.mac = runtime.GOOS == "darwin"
	if systemDark() {
		a.u.theme = darkTheme
	}
	if img, err := png.Decode(bytes.NewReader(iconPNG)); err == nil {
		ebiten.SetWindowIcon([]image.Image{img})
	}
	ebiten.SetWindowTitle("Remote")
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	w, h := 1120, 760
	if a.set.Window[0] >= 640 && a.set.Window[1] >= 480 {
		w, h = a.set.Window[0], a.set.Window[1]
	}
	if m := ebiten.Monitor(); m != nil {
		if mw, mh := m.Size(); mw > 0 {
			w, h = min(w, mw*9/10), min(h, mh*17/20)
		}
	}
	ebiten.SetWindowSize(w, h)
	ebiten.SetWindowSizeLimits(560, 420, -1, -1)
	ebiten.SetWindowClosingHandled(true)
	ebiten.SetScreenClearedEveryFrame(false)
	ebiten.SetRunnableOnUnfocused(true)
	ebiten.SetTPS(ebiten.SyncWithFPS)
	go a.watchComputer()
	a.connect()
	if o.test != nil {
		o.test.start(a)
	}
	if o.Close != nil {
		go func() {
			<-o.Close
			a.post(func() { a.closing = true })
		}()
	}
	err := ebiten.RunGameWithOptions(a, &ebiten.RunGameOptions{X11ClassName: "Remote", X11InstanceName: "remote"})
	for _, v := range a.views {
		v.close()
	}
	a.cancel()
	if a.node != nil {
		a.node.Close()
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoWindow, err)
	}
	return nil
}

// leaveNow says goodbye to the other computers when the system ends the
// program without asking. The system calls it while the loop waits for it to
// handle its events, so nothing else uses a.
func (a *app) leaveNow() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, v := range a.views {
			if v.sess != nil {
				v.sess.Close()
			}
		}
		if a.node != nil {
			a.node.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

func (a *app) settingsPath() string { return filepath.Join(a.o.Dir, "settings.json") }

func (a *app) saveSettings() {
	b, _ := json.MarshalIndent(a.set, "", "  ")
	os.MkdirAll(a.o.Dir, 0o700)
	if err := os.WriteFile(a.settingsPath(), b, 0o600); err != nil {
		a.o.Logf("app: %v", err)
	}
}

// post has the loop run f.
func (a *app) post(f func()) {
	select {
	case a.posts <- f:
	case <-a.ctx.Done():
	}
}

// do runs something that takes a while, once at a time per key, and notes
// what went wrong.
func (a *app) do(key, saying string, f func() error, then func()) {
	if a.busy[key] != "" {
		return
	}
	a.busy[key] = saying
	delete(a.errs, key)
	go func() {
		err := f()
		a.post(func() {
			delete(a.busy, key)
			if err != nil {
				a.errs[key] = err.Error()
			} else if then != nil {
				then()
			}
		})
	}()
}

func (a *app) toast(s string, d time.Duration) {
	a.toastText, a.toastUntil = s, time.Now().Add(d)
}

// watchComputer keeps an eye on the host program of this computer.
func (a *app) watchComputer() {
	for {
		a.lookAtComputer()
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (a *app) lookAtComputer() {
	s := a.o.Computer.State(a.ctx)
	a.post(func() {
		if a.state == nil || len(s.Pending) > len(a.state.Pending) {
			if len(s.Pending) > 0 && !ebiten.IsFocused() {
				ebiten.RequestAttention()
			}
		}
		a.state = &s
	})
}

// connect joins the network and follows it, until the next call.
func (a *app) connect() {
	if a.leave != nil {
		a.leave()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	first, old := a.o.Host, a.node
	a.o.Host = ""
	for len(a.views) > 0 {
		a.quit(a.views[0])
	}
	a.leave, a.node, a.cl, a.netErr, a.online, a.self, a.peers = cancel, nil, nil, "", false, coord.Node{}, nil
	clear(a.waking)
	a.say("", false)
	// post, but only while this is still the network.
	post := func(f func()) {
		a.post(func() {
			if ctx.Err() == nil {
				f()
			}
		})
	}
	wait := func(d time.Duration, news <-chan struct{}) {
		select {
		case <-ctx.Done():
		case <-news:
		case <-time.After(d):
		}
	}
	go func() {
		if old != nil {
			old.Close()
		}
		var node *mesh.Node
		for node == nil {
			if ctx.Err() != nil {
				return
			}
			if !a.o.Computer.State(ctx).Joined {
				wait(500*time.Millisecond, nil)
				continue
			}
			var err error
			if node, err = a.o.Computer.Connect(a.ctx); err != nil {
				node = nil
				post(func() { a.netErr = err.Error() })
				wait(5*time.Second, nil)
			}
		}
		cl := client.New(node, a.o.Logf)
		a.post(func() {
			if ctx.Err() == nil {
				a.node, a.cl, a.netErr = node, cl, ""
			} else {
				go node.Close()
			}
		})
		for ctx.Err() == nil {
			changed := node.Changes()
			var peers []peer
			for _, p := range node.Peers() {
				if p.Host {
					peers = append(peers, peer{p, node.Path(p.Key)})
				}
			}
			sortPeers(peers)
			self := node.Self()
			post(func() {
				a.self, a.peers, a.online = self, peers, self.Name != ""
				a.lookForWoken()
			})
			if first != "" {
				if p, ok := node.FindPeer(first); ok {
					first = ""
					post(func() { a.open(p) })
				}
			}
			wait(2*time.Second, changed)
		}
	}()
}

// title is what the user calls a computer.
func (a *app) title(name string) string {
	if t := a.set.Titles[name]; t != "" {
		return t
	}
	return name
}

func sortPeers(p []peer) {
	rank := func(x peer) string {
		if x.Online {
			return "0" + strings.ToLower(x.Name)
		}
		return "1" + strings.ToLower(x.Name)
	}
	for i := 1; i < len(p); i++ {
		for j := i; j > 0 && rank(p[j]) < rank(p[j-1]); j-- {
			p[j], p[j-1] = p[j-1], p[j]
		}
	}
}

func (a *app) peer(name string) *peer {
	for i := range a.peers {
		if a.peers[i].Name == name {
			return &a.peers[i]
		}
	}
	return nil
}

// ---- waking ----

const wakeLimit = 3 * time.Minute

func (a *app) say(s string, bad bool) { a.note, a.noteBad = s, bad }

func (a *app) wakePeer(p peer) {
	a.waking[p.Name] = time.Now()
	a.say("正在唤醒 "+p.Name+"…", false)
	node := a.node
	go func() {
		res, err := node.Wake(a.ctx, p.Node)
		a.post(func() {
			switch {
			case err != nil:
				delete(a.waking, p.Name)
				a.say("没能发出唤醒信号："+err.Error(), true)
			case !res.Reached():
				delete(a.waking, p.Name)
				a.say("没有设备能唤醒 "+p.Name+"：唤醒信号只能从它所在的局域网里发出，那里要有一台开着的、加入了网络的设备。", true)
			case !a.waking[p.Name].IsZero():
				var from []string
				if res.Here {
					from = append(from, "本机")
				}
				if res.Coordinator {
					from = append(from, "协调服务器")
				}
				from = append(from, res.Via...)
				a.say("已从 "+strings.Join(from, "、")+" 发出唤醒信号，正在等 "+p.Name+" 上线。从睡眠中醒来要几秒，开机要一两分钟。", false)
			}
		})
	}()
}

func (a *app) lookForWoken() {
	for name, since := range a.waking {
		p := a.peer(name)
		if p != nil && p.Online {
			delete(a.waking, name)
			a.say(name+" 已上线，点一下就能连接。", false)
		} else if time.Since(since) > wakeLimit {
			delete(a.waking, name)
			hint := "关机后也要能唤醒的话，主板 BIOS 里的 Wake on LAN 要打开。"
			if p != nil && p.OS == "darwin" {
				hint = "Mac 只能从睡眠中唤醒，关机后不行；笔记本要接着电源。"
			}
			a.say(name+" 没有反应。请检查它的网线和电源，以及网络唤醒设置："+hint, true)
		}
	}
}

// ---- the loop ----

// Update is called for every frame.
func (a *app) Update() error {
	if ebiten.IsWindowBeingClosed() || a.closing {
		if !ebiten.IsFullscreen() && !ebiten.IsWindowMaximized() {
			w, h := ebiten.WindowSize()
			if a.set.Window != [2]int{w, h} {
				a.set.Window = [2]int{w, h}
				a.saveSettings()
			}
		}
		return ebiten.Termination
	}
	if !a.running {
		a.running = true
		onSystemQuit(a.leaveNow)
	}
	a.pace()
	for n := len(a.posts); n > 0; n-- {
		(<-a.posts)()
	}
	now := time.Now()
	u := a.u
	pixelScale = a.scale
	in := u.readInput(a.scale)
	if a.o.test != nil {
		a.o.test.input(&in)
	}
	u.begin(float64(a.size.X)/a.scale, float64(a.size.Y)/a.scale, in, now)
	overlay := a.dialog != nil || u.popup != nil
	u.enabled = !overlay
	if a.cur != nil {
		a.cur.draw(u, overlay)
	} else {
		a.home(u)
	}
	u.enabled = u.popup == nil
	if d := a.dialog; d != nil {
		if !d.draw(a, u) && a.dialog == d {
			a.dialog = nil
			u.focus = ""
		}
	}
	u.enabled = true
	if u.popup != nil {
		was := u.popupNew
		u.popup()
		if was {
			u.popupNew = false
		}
	}
	a.drawToast(u)
	ebiten.SetCursorShape(u.cursor)
	if u.end() {
		a.repaint = true
	}
	return nil
}

// pace waits for the next frame: for a new picture while a computer is
// shown, for input or news otherwise.
func (a *app) pace() {
	mode := 0
	if a.cur != nil {
		mode = 1
	}
	if mode != a.fpsMode {
		a.fpsMode = mode
		// Waiting for the monitor would show every picture a frame late.
		ebiten.SetVsyncEnabled(mode == 0)
	}
	if mode == 1 {
		wait := time.NewTimer(4 * time.Millisecond)
		select {
		case <-a.frames:
		case <-wait.C:
		}
		wait.Stop()
		return
	}
	// The home page is still most of the time.
	if !ebiten.IsFocused() {
		time.Sleep(40 * time.Millisecond)
	}
}

func (a *app) newPicture() {
	select {
	case a.frames <- struct{}{}:
	default:
	}
}

// Draw paints what Update has described, if it has changed.
func (a *app) Draw(screen *ebiten.Image) {
	if !a.repaint {
		return
	}
	a.repaint = false
	screen.Fill(a.u.wall)
	paint(screen, a.u.ops, a.scale, func(dst *ebiten.Image, r rect) {
		if a.cur != nil {
			a.cur.paint(dst, r)
		}
	})
	if a.shot != nil {
		a.shot(screen)
		a.shot = nil
	}
}

// Layout works in real pixels.
func (a *app) Layout(w, h int) (int, int) {
	s := 1.0
	if m := ebiten.Monitor(); m != nil {
		s = m.DeviceScaleFactor()
	}
	p := image.Pt(int(float64(w)*s), int(float64(h)*s))
	if p != a.size || s != a.scale {
		a.size, a.scale, a.repaint = p, s, true
	}
	return p.X, p.Y
}

func (a *app) drawToast(u *ui) {
	if a.toastText == "" || u.now.After(a.toastUntil) {
		a.toastText = ""
		return
	}
	lines := wrap(a.toastText, min(620, u.w-80), styleText)
	w := 0.0
	for _, l := range lines {
		w = max(w, measure(l, styleText))
	}
	h := float64(len(lines)) * styleText.lineHeight()
	r := rect{(u.w - w - 40) / 2, u.h - h - 60, w + 40, h + 24}
	u.shadow(r, 11)
	u.fill(r, 11, u.bezel)
	for i, l := range lines {
		u.text(l, r.x+20, r.y+12+float64(i)*styleText.lineHeight(), styleText, u.onDark)
	}
}
