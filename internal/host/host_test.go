package host

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/stream"
)

func TestPairingLimits(t *testing.T) {
	p, err := loadPairing(filepath.Join(t.TempDir(), "paired.json"))
	if err != nil {
		t.Fatal(err)
	}
	host := key.NewPrivate().Public()
	c := key.NewPrivate().Public()

	// Asking again right away keeps the PIN and its attempt counter.
	a, err := p.Start(c, "c")
	if err != nil {
		t.Fatal(err)
	}
	p.Finish(c, host, "wrong")
	b, _ := p.Start(c, "c")
	if a.PIN != b.PIN || b.attempts != 1 {
		t.Fatalf("PIN renewed: %s -> %s, attempts %d", a.PIN, b.PIN, b.attempts)
	}

	// A client gets a limited number of fresh PINs.
	for i := 0; i < maxPINsPerHour; i++ {
		p.pending[c].issued = time.Now().Add(-time.Minute)
		if _, err = p.Start(c, "c"); err != nil {
			break
		}
	}
	if err == nil {
		t.Fatal("unlimited PINs")
	}

	// Wrong PINs from all clients together lock pairing.
	p.failures, p.failTotal = nil, 0
	for i := 0; i < maxFailuresHour; i++ {
		k := key.NewPrivate().Public()
		if _, err := p.Start(k, "x"); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		p.Finish(k, host, "wrong")
	}
	if _, err := p.Start(key.NewPrivate().Public(), "y"); err == nil {
		t.Fatal("pairing not locked after many wrong PINs")
	}
	p.failures = nil
	for p.failTotal < maxFailuresForAll {
		k := key.NewPrivate().Public()
		p.Start(k, "x")
		p.Finish(k, host, "wrong")
		p.failures = nil
	}
	if _, err := p.Start(key.NewPrivate().Public(), "z"); !errors.Is(err, ErrPairingLocked) {
		t.Fatalf("want locked, got %v", err)
	}

	// The right PIN still works for a fresh store.
	p2, _ := loadPairing(filepath.Join(t.TempDir(), "paired.json"))
	pp, _ := p2.Start(c, "c")
	if err := p2.Finish(c, host, stream.PairProof(pp.PIN, c, host)); err != nil || !p2.IsPaired(c) {
		t.Fatal("pairing failed", err)
	}
}

func testJPEG(t *testing.T, w, h int, c uint8) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = c + uint8(i*7)
	}
	img.Set(0, 0, color.RGBA{255, 255, 255, 255})
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestJPEGSplitter(t *testing.T) {
	frames := [][]byte{testJPEG(t, 64, 48, 1), testJPEG(t, 320, 200, 99), testJPEG(t, 17, 9, 200)}
	var stream []byte
	stream = append(stream, 0x12, 0x34) // garbage before the first image
	for _, f := range frames {
		stream = append(stream, f...)
	}
	js := newJPEGSplitter(bytes.NewReader(stream))
	for i, want := range frames {
		got, err := js.Next()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("frame %d: %d bytes, want %d", i, len(got), len(want))
		}
	}
	if _, err := js.Next(); err == nil {
		t.Fatal("expected EOF")
	}
}

func needFFmpeg(t *testing.T) string {
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	return p
}

// The ffmpeg JPEG source (macOS's JPEG codec) delivers decodable images.
func TestFFmpegJPEG(t *testing.T) {
	ff := needFFmpeg(t)
	v, err := startFFmpegJPEG(FFmpegConfig{Path: ff, Capture: "test", Logf: testLogf(t)}, stream.VideoParams{Codec: "jpeg", Width: 640, Height: 360, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	for i := 0; i < 5; i++ {
		select {
		case f, ok := <-v.Frames():
			if !ok {
				t.Fatal(v.Err())
			}
			img, err := jpeg.Decode(bytes.NewReader(f.data))
			if err != nil || !f.key {
				t.Fatalf("frame %d: %v", i, err)
			}
			if b := img.Bounds(); b.Dx() != 640 || b.Dy() != 360 {
				t.Fatalf("size %v", b)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no frame")
		}
	}
}

// A keyframe request while the encoder is still starting must not restart
// it (a slow encoder would otherwise never get to its first frame).
func TestKeyframeRequestWhileStarting(t *testing.T) {
	cmd := exec.Command("sleep", "30") // stands in for a starting ffmpeg
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer cmd.Process.Kill()
	v := &ffmpegVideo{cfg: FFmpegConfig{Logf: testLogf(t)}, proc: &captureProc{kill: func() { cmd.Process.Kill() }}}
	v.RequestKeyframe()
	if v.restarting || !v.lastRestart.IsZero() {
		t.Fatal("encoder restarted before its first frame")
	}
	v.gotFrame = true // running, but its last keyframe is long ago
	v.RequestKeyframe()
	if !v.restarting {
		t.Fatal("running encoder not restarted for a keyframe")
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("process not killed")
	}
}

// Short stalls pass; frames that waited too long are dropped until the
// next keyframe.
func TestFrameGate(t *testing.T) {
	var g frameGate
	now := time.Now()
	fresh := &encodedFrame{at: now.Add(-50 * time.Millisecond)}
	stale := &encodedFrame{at: now.Add(-maxFrameDelay - time.Millisecond)}
	if send, _ := g.pass(fresh, now); !send {
		t.Fatal("frame delayed by a short stall was dropped")
	}
	if send, want := g.pass(stale, now); send || !want {
		t.Fatal("stale frame sent")
	}
	if send, want := g.pass(fresh, now); send || !want {
		t.Fatal("delta frame sent after a drop")
	}
	if send, _ := g.pass(&encodedFrame{key: true, at: stale.at}, now); !send {
		t.Fatal("keyframe dropped")
	}
	if send, _ := g.pass(fresh, now); !send {
		t.Fatal("keyframe did not end the drop")
	}
}

// When the sender falls behind, frames are dropped until a keyframe instead
// of queueing up.
func TestVideoDropsWhenBehind(t *testing.T) {
	v := &ffmpegVideo{out: make(chan *encodedFrame, videoQueueLen), cfg: FFmpegConfig{Logf: testLogf(t)}}
	v.ctx, v.cancel = contextWithCancel()
	defer v.cancel()
	v.emit(&encodedFrame{key: true})
	for i := 0; i < videoQueueLen+3; i++ {
		v.emit(&encodedFrame{})
	}
	if len(v.out) != videoQueueLen || !v.dropping {
		t.Fatalf("queue %d dropping %v", len(v.out), v.dropping)
	}
	for len(v.out) > 0 {
		<-v.out
	}
	v.emit(&encodedFrame{}) // still waiting for a keyframe: dropped
	if len(v.out) != 0 {
		t.Fatal("delta frame sent while waiting for a keyframe")
	}
	v.emit(&encodedFrame{key: true})
	if len(v.out) != 1 || v.dropping {
		t.Fatal("keyframe did not end the drop")
	}
}

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":        "report.pdf",
		`C:\Users\a\x.txt`:  "x.txt",
		"../../etc/passwd":  "passwd",
		`a<b>:c"d|e?f*.txt`: "a_b__c_d_e_f_.txt",
		"name. ":            "name",
		"..":                "",
		"dir/":              "",
		"":                  "",
	} {
		got, err := cleanName(in)
		if want == "" {
			if err == nil {
				t.Errorf("cleanName(%q) = %q, want error", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("cleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestCaptureArgsDisplay(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("x11grab arguments")
	}
	t.Setenv("DISPLAY", ":1")
	d := &display{Display: stream.Display{X: 1920, Y: 0, W: 2560, H: 1440}}
	args, err := captureArgs(&FFmpegConfig{disp: d}, 60)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	if want := "-f x11grab -framerate 60 -draw_mouse 1 -video_size 2560x1440 -i :1+1920,0"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	args, _ = captureArgs(&FFmpegConfig{Capture: "auto"}, 30)
	if got := strings.Join(args, " "); got != "-f x11grab -framerate 30 -draw_mouse 1 -i :1" {
		t.Fatalf("default: %s", got)
	}
}

func TestPickDisplay(t *testing.T) {
	ds := []display{
		{Display: stream.Display{Name: "a", X: -1920, W: 1920, H: 1080}},
		{Display: stream.Display{Name: "b", W: 2560, H: 1440, Primary: true}},
	}
	if d := pickDisplay(ds, 1); d == nil || d.Name != "a" {
		t.Fatalf("pick 1: %+v", d)
	}
	if d := pickDisplay(ds, 3); defaultIsPrimary != (d != nil && d.Name == "b") {
		t.Fatalf("pick of a missing display: %+v", d)
	}
	if d := pickDisplay(ds, 0); defaultIsPrimary != (d != nil && d.Name == "b") {
		t.Fatalf("default: %+v", d)
	}
}

// testLogf logs to the test until it ends; background goroutines that log
// after the test returned would otherwise panic.
func testLogf(t *testing.T) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); done = true; mu.Unlock() })
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

// Uploads of the same name at the same moment must all be kept.
func TestReservePathConcurrent(t *testing.T) {
	dir := t.TempDir()
	const n = 20
	paths := make(chan string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := reservePath(dir, "a.txt")
			if err != nil {
				t.Error(err)
			}
			paths <- p
		}()
	}
	wg.Wait()
	close(paths)
	seen := map[string]bool{}
	for p := range paths {
		if seen[p] {
			t.Fatalf("%s handed out twice", p)
		}
		seen[p] = true
	}
	if !seen[filepath.Join(dir, "a.txt")] || !seen[filepath.Join(dir, "a (20).txt")] {
		t.Fatalf("names: %v", seen)
	}
}
