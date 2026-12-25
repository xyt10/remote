package host

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// These tests take over a real desktop: they capture it, move its mouse and
// type into a real application. They only run when REMOTE_DESKTOP_TEST is
// set, on CI runners that nobody is using. REMOTE_DESKTOP_OUT, if set, is a
// directory that receives the captured pictures.

func needDesktop(t *testing.T) {
	if os.Getenv("REMOTE_DESKTOP_TEST") == "" {
		t.Skip("set REMOTE_DESKTOP_TEST=1 to let the tests take over this desktop")
	}
}

func saveShot(t *testing.T, name string, b []byte) {
	if dir := os.Getenv("REMOTE_DESKTOP_OUT"); dir != "" {
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Log(err)
		}
	}
}

// contrast is the standard deviation of the picture's brightness: 0 for a
// blank screen, which is what a capture without permission delivers.
func contrast(img image.Image) float64 {
	b := img.Bounds()
	var n, sum, sq float64
	for y := b.Min.Y; y < b.Max.Y; y += 7 {
		for x := b.Min.X; x < b.Max.X; x += 7 {
			r, g, bl, _ := img.At(x, y).RGBA()
			v := float64(r+g+bl) / 3 / 257
			n++
			sum += v
			sq += v * v
		}
	}
	return math.Sqrt(math.Max(0, sq/n-(sum/n)*(sum/n)))
}

func checkPicture(t *testing.T, name string, b []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	saveShot(t, name+".jpg", b)
	c := contrast(img)
	t.Logf("%s: %v, contrast %.1f", name, img.Bounds().Size(), c)
	if c < 2 {
		t.Errorf("%s: the picture is blank", name)
	}
	return img
}

func desktopFFmpeg(t *testing.T) string {
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// h264ToJPEG decodes the last picture of an H.264 stream.
func h264ToJPEG(t *testing.T, ffmpeg string, data []byte) []byte {
	in := filepath.Join(t.TempDir(), "in.h264")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.jpg")
	msg, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-f", "h264", "-i", in, "-update", "1", "-q:v", "3", out).CombinedOutput()
	if err != nil {
		t.Fatalf("decode: %v: %s", err, msg)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func collect(t *testing.T, v VideoSource, d time.Duration) (frames []*encodedFrame, first time.Duration) {
	t.Helper()
	start := time.Now()
	limit := time.After(25 * time.Second)
	var stop <-chan time.Time
	for {
		select {
		case f, ok := <-v.Frames():
			if !ok {
				t.Fatalf("capture ended: %v", v.Err())
			}
			if first == 0 {
				first = time.Since(start)
				stop = time.After(d)
			}
			frames = append(frames, f)
		case <-stop:
			return frames, first
		case <-limit:
			t.Fatal("no picture within 25 s")
		}
	}
}

func TestDesktopCapture(t *testing.T) {
	needDesktop(t)
	ff := desktopFFmpeg(t)
	enc := DetectEncoder(ff)
	t.Logf("encoder %s", enc)
	cfg := FFmpegConfig{Path: ff, Capture: "auto", Encoder: enc, GOP: 2 * time.Second, Logf: testLogf(t), disp: pickDisplay(listDisplays(), 0)}
	check := func(name string, cfg FFmpegConfig) {
		t.Run(name, func(t *testing.T) {
			v, err := startFFmpegVideo(cfg, stream.VideoParams{Codec: "h264", FPS: 30, BitrateKbps: 8000})
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			frames, first := collect(t, v, 5*time.Second)
			var all []byte
			for _, f := range frames {
				all = append(all, f.data...)
			}
			t.Logf("first frame after %v, then %d frames in 5 s, %d bytes", first, len(frames), len(all))
			checkPicture(t, "h264-"+name, h264ToJPEG(t, ff, all))
			if len(frames) < 50 {
				t.Errorf("only %d frames in 5 s", len(frames))
			}
		})
	}
	check("auto", cfg)
	if runtime.GOOS == "windows" {
		gdi := cfg
		gdi.Capture = "-f gdigrab -framerate {fps} -draw_mouse 1 -i desktop"
		check("gdigrab", gdi)
	}
	t.Run("jpeg", func(t *testing.T) {
		p := stream.VideoParams{Codec: "jpeg", FPS: 10, Quality: 70}
		var v VideoSource
		var err error
		if nativeScreenshot {
			v = startJPEGVideo(p, false, cfg.disp, nil, testLogf(t))
		} else {
			v, err = startFFmpegJPEG(cfg, p)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		frames, first := collect(t, v, 2*time.Second)
		t.Logf("first frame after %v, then %d frames in 2 s", first, len(frames))
		if len(frames) > 40 {
			t.Errorf("%d frames in 2 s at 10 fps", len(frames))
		}
		img := checkPicture(t, "jpeg", frames[len(frames)-1].data)
		if w, h := screenSize(); img.Bounds().Dx() != w || img.Bounds().Dy() != h {
			t.Errorf("picture is %v, screen is %dx%d", img.Bounds().Size(), w, h)
		}
	})
}

func eventually(d time.Duration, f func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return true
		}
	}
	return f()
}

func TestDesktopMouse(t *testing.T) {
	needDesktop(t)
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	x0, y0, w, h := pointerSpace()
	near := func(px, py float64) func() bool {
		return func() bool {
			x, y := pointerPos()
			return math.Abs(x-px) <= 2 && math.Abs(y-py) <= 2
		}
	}
	for _, p := range [][2]float64{{0.25, 0.25}, {0.75, 0.6}, {0.5, 0.5}, {1, 1}, {0.3, 0.7}} {
		inj.Inject(&stream.InputEvent{Type: stream.InputMouseAbs, X: int32(p[0] * 65535), Y: int32(p[1] * 65535)})
		wx, wy := x0+p[0]*(w-1), y0+p[1]*(h-1)
		if !eventually(2*time.Second, near(wx, wy)) {
			x, y := pointerPos()
			t.Errorf("pointer at %v,%v, want %v,%v", x, y, wx, wy)
		}
	}
	x, y := pointerPos()
	inj.Inject(&stream.InputEvent{Type: stream.InputMouseRel, X: 40, Y: -30})
	if !eventually(2*time.Second, func() bool { nx, ny := pointerPos(); return nx > x && ny < y }) {
		nx, ny := pointerPos()
		t.Errorf("relative move: %v,%v -> %v,%v", x, y, nx, ny)
	}
}

func TestDesktopKeys(t *testing.T) {
	needDesktop(t)
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	keys := map[string]uint16{"left shift": 42, "left ctrl": 29, "F13": 183, "right ctrl": 97, "right shift": 54, "up": 103}
	if runtime.GOOS == "darwin" { // on Windows these open menus when released
		keys["right alt"], keys["right meta"] = 100, 126
	}
	for name, code := range keys {
		inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: code, Down: true})
		if !eventually(2*time.Second, func() bool { return keyIsDown(code) }) {
			t.Errorf("%s is not down", name)
		}
		inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: code})
		if !eventually(2*time.Second, func() bool { return !keyIsDown(code) }) {
			t.Errorf("%s is still down", name)
		}
	}
	inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: 42, Down: true})
	eventually(2*time.Second, func() bool { return keyIsDown(42) })
	inj.ReleaseAll()
	if !eventually(2*time.Second, func() bool { return !keyIsDown(42) }) {
		t.Error("ReleaseAll left shift down")
	}
}

var editorWarm sync.Once

// Typing into a real editor: keys, a shortcut and Unicode text, read back
// through the clipboard.
func TestDesktopTyping(t *testing.T) {
	needDesktop(t)
	editorWarm.Do(func() { warmUpEditor(t) })
	file := filepath.Join(t.TempDir(), "typed.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopEditor := openEditor(t, ctx, file)
	defer stopEditor()
	time.Sleep(5 * time.Second)
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	press := func(codes ...uint16) {
		for _, c := range codes {
			inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: c, Down: true})
			time.Sleep(30 * time.Millisecond)
		}
		for i := len(codes) - 1; i >= 0; i-- {
			inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: codes[i]})
			time.Sleep(30 * time.Millisecond)
		}
	}
	state := []string{"before the click: " + editorState()}
	clicks := []bool{true, false}
	if runtime.GOOS == "darwin" {
		clicks = nil // the editor has the focus; a click beside it hides all windows
	}
	inj.Inject(&stream.InputEvent{Type: stream.InputMouseAbs, X: 32768, Y: 32768})
	time.Sleep(100 * time.Millisecond)
	for _, down := range clicks {
		inj.Inject(&stream.InputEvent{Type: stream.InputMouseBtn, Button: 0, Down: down})
		time.Sleep(50 * time.Millisecond)
	}
	cb := newClipboard()
	cb.Write("nothing copied")
	state = append(state, "before typing: "+editorState())
	press(42, 35) // Shift+H
	press(23)     // i
	press(57)     // space
	state = append(state, "after the keys: "+editorState())
	const text = "你好 café 😀 Zażółć"
	inj.Inject(&stream.InputEvent{Type: stream.InputText, Text: text})
	waitForEditor(t)
	time.Sleep(time.Second)
	state = append(state, "after the text: "+editorState())
	mod := uint16(29) // Ctrl
	if runtime.GOOS == "darwin" {
		mod = 125 // Command
	}
	press(mod, 30) // select all
	time.Sleep(300 * time.Millisecond)
	press(mod, 46) // copy
	var got string
	eventually(10*time.Second, func() bool { got, _ = cb.Read(); return got != "nothing copied" })
	ok, shot := strings.TrimSpace(got) == "Hi "+text, "typing.jpg"
	if !ok {
		shot = "typing-failed.jpg"
	}
	if b := desktopShot(t); b != nil {
		saveShot(t, shot, b)
	}
	if !ok {
		state = append(state, "in the end: "+editorState())
		t.Errorf("the editor contains %q, want %q\n%s", got, "Hi "+text, strings.Join(state, "\n"))
	}
}

// desktopShot takes one picture of the default display.
func desktopShot(t *testing.T) []byte {
	in, err := captureArgs(&FFmpegConfig{Path: desktopFFmpeg(t), gdi: true, disp: pickDisplay(listDisplays(), 0)}, 30)
	if err != nil {
		t.Log(err)
		return nil
	}
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, in...)
	args = append(args, "-frames:v", "1", "-f", "mjpeg", "-q:v", "4", "pipe:1")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, desktopFFmpeg(t), args...).Output()
	if err != nil {
		t.Logf("screenshot: %v", err)
		return nil
	}
	return b
}

// The computer plays a tone; the captured audio must contain it.
func TestDesktopAudio(t *testing.T) {
	needDesktop(t)
	ff := desktopFFmpeg(t)
	in, err := platformAudio(ff, testLogf(t))
	if err != nil {
		t.Fatal(err)
	}
	if in == nil || in.open == nil {
		t.Skip("no way to capture system audio here")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	tone := filepath.Join(t.TempDir(), "tone.wav")
	if out, err := exec.Command(ff, "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=880:duration=6", "-ar", "48000", "-ac", "2", tone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r, args, err := in.open(ctx)
	if err != nil {
		if noSoundCard(err) {
			t.Skipf("this runner has no sound card: %v", err)
		}
		t.Fatal(err)
	}
	defer r.Close()
	t.Logf("format %v", args)
	stop := playSound(t, tone)
	defer stop()
	if args[1] != "f32le" {
		t.Skipf("cannot judge %s", args[1])
	}
	peak, bytes := 0.0, 0
	buf := make([]byte, 4096)
	start, heard := time.Now(), time.Duration(0)
	// The first second takes in what has piled up until now; the 5 s after it
	// are judged. The player can take longer than that to start, the first time.
	const from, to = time.Second, 6 * time.Second
	for time.Since(start) < to || peak < 0.001 && time.Since(start) < 20*time.Second {
		n, err := io.ReadFull(r, buf)
		if err != nil {
			t.Fatal(err)
		}
		if at := time.Since(start); at >= from && at < to {
			bytes += n
		}
		for i := 0; i+4 <= n; i += 4 {
			peak = max(peak, math.Abs(float64(math.Float32frombits(binary.LittleEndian.Uint32(buf[i:])))))
		}
		if heard == 0 && peak >= 0.001 {
			heard = time.Since(start)
		}
	}
	r.Close()
	time.Sleep(time.Second) // the capture logs what it saw
	secs := float64(bytes) / 48000 / 8
	t.Logf("%.1f s of audio in 5 s, peak %.3f, first heard after %v", secs, peak, heard.Round(time.Millisecond))
	if secs < 4.5 || secs > 5.5 {
		t.Errorf("got %.1f s of audio in 5 s", secs)
	}
	if peak < 0.001 {
		t.Error("the tone was not captured")
	}
}

// The PIN window stays until the PIN is used, then goes away by itself.
func TestDesktopPINWindow(t *testing.T) {
	needDesktop(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { showPIN(ctx, "测试 laptop", "1234"); close(done) }()
	select {
	case <-done:
		t.Fatal("the window closed at once")
	case <-time.After(4 * time.Second):
	}
	if !pinWindowVisible(t) {
		t.Error("the window cannot be seen")
	}
	if b := desktopShot(t); b != nil {
		saveShot(t, "pin-window.jpg", b)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the window stays open")
	}
}

// With the monitors blacked out the stream still shows the desktop, and the
// mouse and keyboard of the one who watches still work.
func TestDesktopPrivacy(t *testing.T) {
	needDesktop(t)
	if !canPrivacy() {
		t.Skip("not on this system")
	}
	end, err := startPrivacy(testLogf(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { end() }()
	time.Sleep(1500 * time.Millisecond) // it covers the screen again and again
	b := desktopShot(t)
	if b == nil {
		t.Fatal("no picture")
	}
	checkPicture(t, "privacy", b)
	if runtime.GOOS == "windows" {
		ff := desktopFFmpeg(t)
		cfg := FFmpegConfig{Path: ff, Capture: "auto", Encoder: DetectEncoder(ff), GOP: 2 * time.Second, Logf: testLogf(t), disp: pickDisplay(listDisplays(), 0)}
		v, err := startFFmpegVideo(cfg, stream.VideoParams{Codec: "h264", FPS: 30, BitrateKbps: 8000})
		if err != nil {
			t.Fatal(err)
		}
		frames, _ := collect(t, v, 2*time.Second)
		v.Close()
		var all []byte
		for _, f := range frames {
			all = append(all, f.data...)
		}
		checkPicture(t, "privacy-stream", h264ToJPEG(t, ff, all))
	}
	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	x0, y0, w, h := pointerSpace()
	inj.Inject(&stream.InputEvent{Type: stream.InputMouseAbs, X: 65535 / 3, Y: 65535 / 3})
	if !eventually(2*time.Second, func() bool {
		x, y := pointerPos()
		return math.Abs(x-x0-w/3) <= 3 && math.Abs(y-y0-h/3) <= 3
	}) {
		x, y := pointerPos()
		t.Errorf("pointer at %v,%v", x, y)
	}
	inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: 42, Down: true})
	if !eventually(2*time.Second, func() bool { return keyIsDown(42) }) {
		t.Error("shift is not down")
	}
	inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: 42})
	// Off and on again, as from the menu.
	end()
	if end, err = startPrivacy(testLogf(t)); err != nil {
		end = func() {}
		t.Fatalf("the second time: %v", err)
	}
}
