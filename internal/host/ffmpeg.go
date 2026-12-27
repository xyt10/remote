package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// encodedFrame is what a video source produces.
type encodedFrame struct {
	key  bool
	data []byte
	at   time.Time // when the encoder delivered it
}

// maxFrameDelay is how long a delta frame may wait for the network. Short
// stalls (Wi-Fi hiccups, a big keyframe ahead in the queue) are absorbed;
// frames that waited longer are dropped, and a keyframe requested, so the
// delay does not stay in the stream.
const maxFrameDelay = 150 * time.Millisecond

// frameGate decides, at send time, which frames are still worth sending.
type frameGate struct{ skipping bool }

// pass reports whether to send f, and whether a keyframe is needed because
// the decoder lost its reference.
func (g *frameGate) pass(f *encodedFrame, now time.Time) (send, wantKey bool) {
	if f.key {
		g.skipping = false
		return true, false
	}
	if g.skipping {
		return false, true
	}
	if !f.at.IsZero() && now.Sub(f.at) > maxFrameDelay {
		g.skipping = true
		return false, true
	}
	return true, false
}

// VideoSource produces encoded video frames.
type VideoSource interface {
	Frames() <-chan *encodedFrame
	// RequestKeyframe asks for a keyframe soon (after packet loss).
	RequestKeyframe()
	// Err returns why Frames was closed.
	Err() error
	Close()
}

// FFmpegConfig describes how to capture and encode with ffmpeg.
type FFmpegConfig struct {
	Path    string        // ffmpeg binary
	Capture string        // "auto", "test" or raw ffmpeg input arguments
	Encoder string        // ffmpeg encoder name, or "auto"; several with commas, one for each codec
	GOP     time.Duration // keyframe interval
	Logf    func(string, ...any)

	more   map[string]string // encoders for "hevc" and "av1", if there are any
	disp   *display          // monitor to capture (nil: default)
	gdi    bool              // Windows: Desktop Duplication does not work here, use GDI
	notice func(code string) // tells the client why the picture stands still (nil: nobody listens)
}

// captureArgs returns the ffmpeg input arguments for screen capture of a
// monitor (nil: the default one). {fps} in a custom capture string is
// replaced by the frame rate.
func captureArgs(cfg *FFmpegConfig, fps int) ([]string, error) {
	f, d := strconv.Itoa(fps), cfg.disp
	switch cfg.Capture {
	case "", "auto":
		switch runtime.GOOS {
		case "linux":
			display := os.Getenv("DISPLAY")
			if display == "" {
				display = ":0"
			}
			args := []string{"-f", "x11grab", "-framerate", f, "-draw_mouse", "1"}
			if d != nil {
				args = append(args, "-video_size", fmt.Sprintf("%dx%d", d.W, d.H))
				display += fmt.Sprintf("+%d,%d", d.X, d.Y)
			}
			return append(args, "-i", display), nil
		case "windows":
			return windowsCapture(cfg, f), nil
		case "darwin":
			screen := 0
			if d != nil {
				screen = d.index
			}
			return []string{"-f", "avfoundation", "-framerate", f, "-capture_cursor", "1", "-i", fmt.Sprintf("Capture screen %d:none", screen)}, nil
		}
		return nil, fmt.Errorf("no default screen capture for %s, use -capture", runtime.GOOS)
	case "test":
		return []string{"-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=" + f}, nil
	}
	args := splitArgs(strings.ReplaceAll(cfg.Capture, "{fps}", f))
	if len(args) == 0 {
		return nil, errors.New("empty capture arguments")
	}
	return args, nil
}

// windowsCapture prefers DXGI Desktop Duplication (ffmpeg's ddagrab, the
// API Sunshine uses: fast, captures full screen games) and falls back to
// GDI. ddagrab only reaches the outputs of the first graphics adapter;
// monitors on another one are captured with GDI, and so is everything on
// machines where Duplication fails (no Direct3D 11 device, as on many
// virtual machines; laptops whose screen hangs off the other GPU).
//
// duplicationFailed is when it last failed: the next streams go straight to
// GDI for a while.
func windowsCapture(cfg *FFmpegConfig, fps string) []string {
	d := cfg.disp
	if !cfg.gdi && time.Now().Unix()-duplicationFailed.Load() > 600 && (d == nil || d.adapter == 0) && hasFilter(cfg.Path, "ddagrab") {
		idx := 0
		if d != nil {
			idx = d.index
		}
		return []string{"-f", "lavfi", "-i", fmt.Sprintf("ddagrab=output_idx=%d:draw_mouse=1:framerate=%s,hwdownload,format=bgra", idx, fps)}
	}
	x, y := 0, 0
	w, h := screenSize()
	if d != nil {
		x, y, w, h = d.X, d.Y, d.W, d.H
	}
	args := []string{"-f", "gdigrab", "-framerate", fps, "-draw_mouse", "1"}
	if w > 0 && h > 0 {
		args = append(args, "-offset_x", strconv.Itoa(x), "-offset_y", strconv.Itoa(y), "-video_size", fmt.Sprintf("%dx%d", w, h))
	}
	return append(args, "-i", "desktop")
}

var duplicationFailed atomic.Int64 // unix time

var filterCache sync.Map

// hasFilter reports whether ffmpeg was built with a filter.
func hasFilter(ffmpeg, name string) bool {
	if v, ok := filterCache.Load(name); ok {
		return v.(bool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-filters")
	hideWindow(cmd)
	out, _ := cmd.Output()
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == name {
			found = true
		}
	}
	filterCache.Store(name, found)
	return found
}

// encoderArgs returns low latency settings for an ffmpeg encoder.
func encoderArgs(enc string, p stream.VideoParams, gop int) (pre, post []string) {
	kbps := strconv.Itoa(p.BitrateKbps) + "k"
	buf := strconv.Itoa(max(p.BitrateKbps*2/max(p.FPS, 1), 50)) + "k" // ~2 frames of buffer
	// Without the tags players have to guess, and they guess BT.709 where
	// ffmpeg converts to BT.601.
	scale := scaleFilter(p) + "scale=out_color_matrix=bt709:out_range=tv,"
	vf := scale + "format=yuv420p"
	switch enc {
	case "h264_nvenc", "hevc_nvenc", "av1_nvenc":
		post = []string{"-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-rc", "cbr", "-delay", "0"}
	case "h264_qsv":
		post = []string{"-preset", "veryfast", "-async_depth", "1", "-look_ahead", "0"}
		vf = scale + "format=nv12"
	case "hevc_qsv", "av1_qsv":
		post = []string{"-preset", "veryfast", "-async_depth", "1"}
		vf = scale + "format=nv12"
	case "hevc_amf", "av1_amf":
		post = []string{"-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr", "-async_depth", "1"}
	case "hevc_vaapi", "av1_vaapi":
		pre = []string{"-vaapi_device", "/dev/dri/renderD128"}
		post = []string{"-async_depth", "1"}
		vf = scale + "format=nv12,hwupload"
	case "libx265":
		post = []string{"-preset", "ultrafast", "-tune", "zerolatency", "-x265-params", "log-level=error:scenecut=0"}
	case "libaom-av1":
		post = []string{"-usage", "realtime", "-cpu-used", "8", "-lag-in-frames", "0", "-row-mt", "1"}
	case "h264_amf":
		post = []string{"-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr"}
	case "h264_videotoolbox", "hevc_videotoolbox":
		post = []string{"-realtime", "1", "-prio_speed", "1"}
		vf = scale + "format=nv12"
	case "h264_vaapi":
		pre = []string{"-vaapi_device", "/dev/dri/renderD128"}
		vf = scale + "format=nv12,hwupload"
	default:
		if codecOf(enc) != "h264" {
			break // as its name says, with the settings it has
		}
		enc = "libx264"
		post = []string{"-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "nal-hrd=cbr:force-cfr=1"}
	}
	post = append([]string{"-vf", vf, "-c:v", enc}, post...)
	post = append(post, "-b:v", kbps, "-maxrate", kbps, "-bufsize", buf, "-g", strconv.Itoa(gop), "-bf", "0",
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv")
	return pre, post
}

// scaleFilter fits the picture inside the requested size: never upscale,
// keep the dimensions even. Empty, or ending in a comma.
func scaleFilter(p stream.VideoParams) string {
	if p.Width <= 0 || p.Height <= 0 {
		return ""
	}
	return fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=bilinear,scale=trunc(iw/2)*2:trunc(ih/2)*2,", p.Width, p.Height)
}

// DetectEncoder tries hardware encoders and returns the first that works.
func DetectEncoder(ffmpeg string) string {
	var cands []string
	switch runtime.GOOS {
	case "windows":
		cands = []string{"h264_nvenc", "h264_qsv", "h264_amf"}
	case "darwin":
		cands = []string{"h264_videotoolbox"}
	default:
		cands = []string{"h264_nvenc", "h264_vaapi", "h264_qsv"}
	}
	for _, enc := range cands {
		if encoderWorks(ffmpeg, enc) {
			return enc
		}
	}
	return "libx264"
}

func encoderWorks(ffmpeg, enc string) bool {
	pre, post := encoderArgs(enc, stream.VideoParams{FPS: 30, BitrateKbps: 2000}, 30)
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, pre...)
	args = append(args, "-f", "lavfi", "-i", "color=black:s=640x360:r=30", "-frames:v", "5")
	args = append(args, post...)
	args = append(args, "-f", "null", "-")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	hideWindow(cmd)
	return cmd.Run() == nil
}

// chooseEncoders settles which encoder is used for each codec. HEVC and AV1
// are there only if the graphics card does them: without it they cost far
// more time than H.264.
func (cfg *FFmpegConfig) chooseEncoders() {
	cfg.more = map[string]string{}
	if cfg.Encoder != "" && cfg.Encoder != "auto" {
		first := ""
		for _, e := range strings.Split(cfg.Encoder, ",") {
			if c := codecOf(e); c != "h264" {
				cfg.more[c] = e
			} else if first == "" {
				first = e
			}
		}
		if cfg.Encoder = first; first == "" {
			cfg.Encoder = "libx264"
		}
		return
	}
	cfg.Encoder = DetectEncoder(cfg.Path)
	_, maker, ok := strings.Cut(cfg.Encoder, "_")
	if !ok {
		return
	}
	var works [2]bool
	var wg sync.WaitGroup
	cands := [2]string{"hevc_" + maker, "av1_" + maker}
	for i, e := range cands {
		wg.Go(func() { works[i] = encoderWorks(cfg.Path, e) })
	}
	wg.Wait()
	for i, e := range cands {
		if works[i] {
			cfg.more[codecOf(e)] = e
		}
	}
}

// codecOf tells what an ffmpeg encoder makes.
func codecOf(enc string) string {
	switch {
	case strings.HasPrefix(enc, "hevc"), strings.HasPrefix(enc, "libx265"):
		return "hevc"
	case strings.Contains(enc, "av1"):
		return "av1"
	}
	return "h264"
}

type ffmpegVideo struct {
	cfg    FFmpegConfig
	enc    string // the encoder; owned by run
	params stream.VideoParams
	mjpeg  bool // every frame a JPEG
	out    chan *encodedFrame
	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	proc        *captureProc
	gotFrame    bool // the current ffmpeg process has produced a frame
	lastKey     time.Time
	lastRestart time.Time
	restarting  bool
	err         error

	dropping bool // owned by pump: a frame was dropped, wait for a keyframe
}

// The frame queue absorbs short network stalls (about 130 ms at 60 fps);
// frames that wait too long are dropped by frameGate in the sender, and
// when even the queue is full the source drops them itself. Every frame of
// the JPEG mode stands alone, so it keeps only the newest two.
const (
	videoQueueLen = 8
	jpegQueueLen  = 2
)

func startFFmpegVideo(cfg FFmpegConfig, p stream.VideoParams) (*ffmpegVideo, error) {
	return newFFmpegVideo(cfg, p, false)
}

// startFFmpegJPEG captures with ffmpeg and encodes every frame as a JPEG.
// It is the JPEG codec on platforms where we cannot grab the screen in pure
// Go (macOS without cgo).
func startFFmpegJPEG(cfg FFmpegConfig, p stream.VideoParams) (*ffmpegVideo, error) {
	if p.FPS <= 0 || p.FPS > 60 {
		p.FPS = 30
	}
	if p.Quality <= 0 || p.Quality > 100 {
		p.Quality = 70
	}
	return newFFmpegVideo(cfg, p, true)
}

func newFFmpegVideo(cfg FFmpegConfig, p stream.VideoParams, mjpeg bool) (*ffmpegVideo, error) {
	if _, err := captureArgs(&cfg, p.FPS); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	qlen := videoQueueLen
	if mjpeg {
		qlen = jpegQueueLen
	}
	v := &ffmpegVideo{cfg: cfg, enc: cfg.Encoder, params: p, mjpeg: mjpeg, out: make(chan *encodedFrame, qlen), ctx: ctx, cancel: cancel}
	if e := cfg.more[p.Codec]; e != "" {
		v.enc = e
	}
	go v.run()
	return v, nil
}

func (v *ffmpegVideo) Frames() <-chan *encodedFrame { return v.out }
func (v *ffmpegVideo) Close()                       { v.cancel() }
func (v *ffmpegVideo) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// RequestKeyframe restarts the encoder when the next periodic keyframe is
// too far away. An ffmpeg child process cannot be told to emit an IDR frame,
// and restarting it is the fastest way to get one.
func (v *ffmpegVideo) RequestKeyframe() {
	if v.mjpeg {
		return // every frame is a keyframe
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	// While ffmpeg is still starting (hardware encoders and capture APIs can
	// take seconds) its first frame is a keyframe anyway; killing it would
	// only start the wait again.
	if v.proc == nil || !v.gotFrame {
		return
	}
	if now.Sub(v.lastKey) < 500*time.Millisecond || now.Sub(v.lastRestart) < 2*time.Second {
		return
	}
	if gop := v.cfg.GOP; gop > 0 && gop-now.Sub(v.lastKey) < time.Second {
		return // a periodic keyframe is coming anyway
	}
	v.lastRestart = now
	v.restarting = true
	v.cfg.Logf("host: restarting encoder for a keyframe")
	v.proc.kill()
}

// follow replaces an ffmpeg that runs on another desktop than the one now
// on screen, without counting it as a failure.
func (v *ffmpegVideo) follow(desktop string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.proc != nil && v.proc.desktop != desktop && !v.restarting {
		v.restarting = true
		v.proc.kill()
	}
}

// usesDuplication tells whether the next run captures with Desktop
// Duplication, which GDI can stand in for.
func (v *ffmpegVideo) usesDuplication() bool {
	in, _ := captureArgs(&v.cfg, v.params.FPS)
	return len(in) == 4 && strings.HasPrefix(in[3], "ddagrab")
}

func (v *ffmpegVideo) args() []string {
	in, _ := captureArgs(&v.cfg, v.params.FPS)
	var rate []string
	if in[0] == "-f" && in[1] == "avfoundation" {
		// ffmpeg takes AVFoundation's time base for its frame rate, a
		// million a second: H.264 would get a few bits per frame (a grey
		// picture) and JPEG hundreds of copies of each.
		rate = []string{"-r", strconv.Itoa(max(v.params.FPS, 1))}
	}
	if v.mjpeg {
		// ffmpeg's JPEG quality scale: 2 (best) .. 31 (worst).
		q := 2 + (100-v.params.Quality)*29/99
		args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer"}
		args = append(args, in...)
		args = append(args, rate...)
		// Threads that take a picture each would keep it until the next ones
		// come.
		return append(args, "-vf", scaleFilter(v.params)+"format=yuvj420p", "-c:v", "mjpeg", "-thread_type", "slice", "-q:v", strconv.Itoa(q),
			"-an", "-f", "mjpeg", "-flush_packets", "1", "pipe:1")
	}
	gop := int(v.cfg.GOP.Seconds() * float64(v.params.FPS))
	if gop <= 0 {
		gop = 100000
	}
	pre, post := encoderArgs(v.enc, v.params, gop)
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer"}
	args = append(args, pre...)
	args = append(args, in...)
	args = append(args, rate...)
	args = append(args, post...)
	if codecOf(v.enc) != "h264" {
		return append(args, "-an", "-fps_mode", "cfr", "-f", "avi", "-flush_packets", "1", "pipe:1")
	}
	return append(args, "-an", "-f", "flv", "-flvflags", "no_duration_filesize", "-flush_packets", "1", "pipe:1")
}

func (v *ffmpegVideo) run() {
	defer close(v.out)
	auto := v.cfg.Capture == "" || v.cfg.Capture == "auto"
	if auto {
		// The lock screen and administrator prompts are on a desktop of
		// their own; ffmpeg only sees the one it was started on.
		go watchInputDesktop(v.ctx, v.follow)
	}
	if auto && !ScreenCaptureAllowed() && v.cfg.notice != nil {
		v.cfg.notice(NoticeScreenPermission)
		defer v.cfg.notice("")
	}
	failures := 0
	for v.ctx.Err() == nil {
		if auto && !waitForDesktop(v.ctx, v.cfg.notice) {
			return
		}
		start := time.Now()
		desktop, err := v.runOnce()
		if v.ctx.Err() != nil {
			return
		}
		v.mu.Lock()
		restarting, worked := v.restarting, v.gotFrame
		v.restarting = false
		v.mu.Unlock()
		if restarting {
			continue
		}
		if auto && desktop != inputDesktopName() {
			continue // the desktop was switched away under ffmpeg
		}
		if auto && !worked && !ScreenCaptureAllowed() {
			// The host starts afresh when the user grants it; until then
			// the client has been told, and stays connected.
			select {
			case <-v.ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		if worked && time.Since(start) > 10*time.Second {
			failures = 0
		}
		failures++
		v.cfg.Logf("host: video encoder stopped: %v", err)
		if !worked && failures >= 2 && !v.mjpeg && v.enc != "libx264" && !(v.usesDuplication() && strings.Contains(err.Error(), "ddagrab")) {
			// A driver update, or all sessions of the graphics card taken.
			// The client sees by the pictures what they are encoded with.
			next := "libx264"
			if codecOf(v.enc) != "h264" {
				next = v.cfg.Encoder
			}
			v.cfg.Logf("host: the encoder %s does not work now, using %s instead", v.enc, next)
			v.enc = next
			failures = 0
			continue
		}
		if !worked && failures >= 2 && v.usesDuplication() {
			v.cfg.Logf("host: Desktop Duplication does not work here, capturing with GDI instead")
			v.cfg.gdi = true
			duplicationFailed.Store(time.Now().Unix())
			failures = 0
			continue
		}
		if failures >= 5 || !worked && failures >= 3 {
			v.mu.Lock()
			v.err = fmt.Errorf("video capture failed: %v", err)
			v.mu.Unlock()
			return
		}
		// Changing the resolution or starting a full screen game ends the
		// capture; pick up again at once then.
		pause := time.Second
		if worked || v.usesDuplication() {
			pause = 200 * time.Millisecond
		}
		select {
		case <-v.ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// runOnce runs one ffmpeg to its end and tells which desktop it was on.
// firstFrameTimeout is how long ffmpeg may take to deliver a picture. Without
// the macOS permission it waits forever, and drivers can hang.
const firstFrameTimeout = 15 * time.Second

// stallTimeout is how long a running ffmpeg may go without a new picture.
// Every capture repeats a picture that does not change, but the one of macOS
// can go silent when the screen gets locked.
const stallTimeout = 3 * time.Second

func (v *ffmpegVideo) runOnce() (desktop string, err error) {
	args := v.args()
	v.cfg.Logf("host: %s %s", v.cfg.Path, strings.Join(args, " "))
	v.mu.Lock()
	v.gotFrame = false
	v.mu.Unlock()
	p, err := startCaptureProc(v.ctx, v.cfg.Path, args)
	if err != nil {
		return inputDesktopName(), err
	}
	v.mu.Lock()
	v.proc = p
	v.mu.Unlock()
	var stuck atomic.Bool
	watchdog := time.AfterFunc(firstFrameTimeout, func() {
		v.mu.Lock()
		got := v.gotFrame
		v.mu.Unlock()
		if !got {
			stuck.Store(true)
			p.kill()
		}
	})
	readErr := v.pump(p.stdout)
	watchdog.Stop()
	p.kill()
	waitErr := p.wait()
	v.mu.Lock()
	v.proc = nil
	v.mu.Unlock()
	if stuck.Load() {
		return p.desktop, fmt.Errorf("no picture within %v %s", firstFrameTimeout, strings.TrimSpace(p.stderr.String()))
	}
	if msg := strings.TrimSpace(p.stderr.String()); msg != "" {
		return p.desktop, errors.New(msg)
	}
	if waitErr != nil {
		return p.desktop, waitErr
	}
	return p.desktop, readErr
}

// captureProc is a running ffmpeg that writes video to stdout.
type captureProc struct {
	desktop string // Windows desktop it runs on
	stdout  io.Reader
	stderr  *bytes.Buffer // complete after wait
	kill    func()
	wait    func() error
}

func execCaptureProc(ctx context.Context, path string, args []string) (*captureProc, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	hideWindow(cmd)
	p := &captureProc{stderr: &bytes.Buffer{}, wait: cmd.Wait}
	cmd.Stderr = &limitedWriter{w: p.stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.stdout, p.kill = stdout, func() { cmd.Process.Kill() }
	return p, nil
}

func (v *ffmpegVideo) pump(r io.Reader) error {
	var next func() (*encodedFrame, error)
	if v.mjpeg {
		js := newJPEGSplitter(r)
		next = func() (*encodedFrame, error) {
			b, err := js.Next()
			return &encodedFrame{key: true, data: b}, err
		}
	} else {
		var fr interface{ Next() (*avFrame, error) }
		var err error
		if codec := codecOf(v.enc); codec == "h264" {
			fr, err = newFLVReader(r)
		} else {
			fr, err = newAVIReader(r, codec)
		}
		if err != nil {
			return err
		}
		next = func() (*encodedFrame, error) {
			f, err := fr.Next()
			if err != nil {
				return nil, err
			}
			return &encodedFrame{key: f.key, data: f.data}, nil
		}
	}
	stall := time.AfterFunc(firstFrameTimeout, v.restartStalled)
	defer stall.Stop()
	for {
		f, err := next()
		stall.Stop() // a slow network is no reason
		if err != nil {
			return err
		}
		f.at = time.Now()
		v.mu.Lock()
		v.gotFrame = true
		if f.key {
			v.lastKey = time.Now()
		}
		v.mu.Unlock()
		if !v.emit(f) {
			return nil
		}
		stall.Reset(stallTimeout)
	}
}

func (v *ffmpegVideo) restartStalled() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.proc != nil && v.gotFrame && !v.restarting {
		v.cfg.Logf("host: no new picture for %v, starting the capture again", stallTimeout)
		v.restarting = true
		v.proc.kill()
	}
}

// emit hands a frame to the sender. It returns false once the source is
// closed.
func (v *ffmpegVideo) emit(f *encodedFrame) bool {
	if v.dropping && !f.key {
		// The decoder cannot use frames after a dropped one: skip them
		// until the keyframe we asked for arrives.
		v.RequestKeyframe()
		return true
	}
	if f.key && !v.mjpeg {
		// A keyframe ends a drop; wait for room rather than lose it.
		select {
		case v.out <- f:
			v.dropping = false
			return true
		case <-v.ctx.Done():
			return false
		}
	}
	select {
	case v.out <- f:
	case <-v.ctx.Done():
		return false
	default:
		// The network has been stalled for the whole queue: drop rather
		// than block ffmpeg.
		if !v.mjpeg {
			v.dropping = true
			v.RequestKeyframe()
		}
	}
	return true
}

// ---- audio ----

// AudioSource produces Opus packets (48 kHz stereo, 10 ms).
type AudioSource interface {
	Packets() <-chan []byte
	Close()
}

// audioInput is where ffmpeg reads sound from: input arguments, and for
// platform capture APIs that ffmpeg lacks (WASAPI loopback) a pipe that
// feeds raw PCM on ffmpeg's stdin.
type audioInput struct {
	args []string
	// open starts platform capture and returns the PCM stream plus the
	// ffmpeg input arguments describing it. Nil when args are enough.
	open func(ctx context.Context) (io.ReadCloser, []string, error)
}

// resolveAudio turns the -audio flag into an input; nil means no audio.
func resolveAudio(ffmpeg, spec string, logf func(string, ...any)) (*audioInput, error) {
	switch spec {
	case "", "off":
		return nil, nil
	case "auto":
		return platformAudio(ffmpeg, logf)
	case "test":
		return &audioInput{args: []string{"-re", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000"}}, nil
	}
	return &audioInput{args: splitArgs(spec)}, nil
}

type ffmpegAudio struct {
	out    chan []byte
	cancel context.CancelFunc
}

func startFFmpegAudio(path string, in *audioInput, logf func(string, ...any)) *ffmpegAudio {
	ctx, cancel := context.WithCancel(context.Background())
	a := &ffmpegAudio{out: make(chan []byte, 64), cancel: cancel}
	go func() {
		defer close(a.out)
		for fails := 1; ctx.Err() == nil; fails++ {
			start := time.Now()
			err := a.runOnce(ctx, path, in)
			if ctx.Err() != nil {
				return
			}
			if time.Since(start) > 10*time.Second {
				fails = 1
			}
			// Headphones or speakers may be connected later, so keep trying,
			// but quietly.
			pause := time.Second
			if fails <= 3 {
				logf("host: audio capture stopped: %v", err)
			} else {
				pause = 10 * time.Second
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
	}()
	return a
}

func (a *ffmpegAudio) runOnce(ctx context.Context, path string, in *audioInput) error {
	inArgs := in.args
	var stdin io.ReadCloser
	if in.open != nil {
		var err error
		stdin, inArgs, err = in.open(ctx)
		if err != nil {
			return err
		}
		defer stdin.Close()
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer"}
	if stdin != nil {
		args = args[:3] // reading stdin: drop -nostdin
		args = append(args, "-fflags", "nobuffer")
	}
	args = append(args, inArgs...)
	args = append(args, "-vn", "-ac", "2", "-ar", "48000", "-c:a", "libopus", "-b:a", "128k",
		"-application", "lowdelay", "-frame_duration", "10",
		"-f", "ogg", "-page_duration", "10000", "-flush_packets", "1", "pipe:1")
	cmd := exec.CommandContext(ctx, path, args...)
	hideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	cmd.Stdin = stdin
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	or := newOggReader(stdout)
	for {
		pkt, err := or.Next()
		if err != nil {
			break
		}
		if bytes.HasPrefix(pkt, []byte("OpusHead")) || bytes.HasPrefix(pkt, []byte("OpusTags")) {
			continue
		}
		select {
		case a.out <- pkt:
		default: // never let audio back up
		}
	}
	cmd.Process.Kill()
	werr := cmd.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return errors.New(msg)
	}
	return werr
}

func (a *ffmpegAudio) Packets() <-chan []byte { return a.out }
func (a *ffmpegAudio) Close()                 { a.cancel() }

// ---- helpers ----

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// copyFrom drains r, keeping the first n bytes.
func (l *limitedWriter) copyFrom(r io.Reader) { io.Copy(l, r) }

// splitArgs splits a command line, honouring single and double quotes.
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	inArg := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inArg = true
		case r == ' ' || r == '\t' || r == '\n':
			if inArg {
				out = append(out, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(r)
			inArg = true
		}
	}
	if inArg {
		out = append(out, cur.String())
	}
	return out
}
