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
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// encodedFrame is what a video source produces.
type encodedFrame struct {
	key  bool
	data []byte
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
	Encoder string        // ffmpeg H.264 encoder name, or "auto"
	GOP     time.Duration // keyframe interval
	Logf    func(string, ...any)
}

// captureArgs returns the ffmpeg input arguments for screen capture.
// {fps} in a custom capture string is replaced by the frame rate.
func captureArgs(capture string, fps int) ([]string, error) {
	f := strconv.Itoa(fps)
	switch capture {
	case "", "auto":
		switch runtime.GOOS {
		case "linux":
			display := os.Getenv("DISPLAY")
			if display == "" {
				display = ":0"
			}
			return []string{"-f", "x11grab", "-framerate", f, "-draw_mouse", "1", "-i", display}, nil
		case "windows":
			return []string{"-f", "gdigrab", "-framerate", f, "-draw_mouse", "1", "-i", "desktop"}, nil
		case "darwin":
			return []string{"-f", "avfoundation", "-framerate", f, "-capture_cursor", "1", "-i", "Capture screen 0:none"}, nil
		}
		return nil, fmt.Errorf("no default screen capture for %s, use -capture", runtime.GOOS)
	case "test":
		return []string{"-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=" + f}, nil
	}
	args := splitArgs(strings.ReplaceAll(capture, "{fps}", f))
	if len(args) == 0 {
		return nil, errors.New("empty capture arguments")
	}
	return args, nil
}

// encoderArgs returns low latency settings for an ffmpeg H.264 encoder.
func encoderArgs(enc string, p stream.VideoParams, gop int) (pre, post []string) {
	kbps := strconv.Itoa(p.BitrateKbps) + "k"
	buf := strconv.Itoa(max(p.BitrateKbps*2/max(p.FPS, 1), 50)) + "k" // ~2 frames of buffer
	scale := ""
	if p.Width > 0 && p.Height > 0 {
		// Fit inside the requested size, never upscale, keep dimensions even.
		scale = fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=bilinear,scale=trunc(iw/2)*2:trunc(ih/2)*2,", p.Width, p.Height)
	}
	vf := scale + "format=yuv420p"
	switch enc {
	case "h264_nvenc":
		post = []string{"-preset", "p1", "-tune", "ull", "-zerolatency", "1", "-rc", "cbr", "-delay", "0"}
	case "h264_qsv":
		post = []string{"-preset", "veryfast", "-async_depth", "1", "-look_ahead", "0"}
		vf = scale + "format=nv12"
	case "h264_amf":
		post = []string{"-usage", "ultralowlatency", "-quality", "speed", "-rc", "cbr"}
	case "h264_videotoolbox":
		post = []string{"-realtime", "1", "-prio_speed", "1"}
		vf = scale + "format=nv12"
	case "h264_vaapi":
		pre = []string{"-vaapi_device", "/dev/dri/renderD128"}
		vf = scale + "format=nv12,hwupload"
	default: // libx264
		enc = "libx264"
		post = []string{"-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "nal-hrd=cbr:force-cfr=1"}
	}
	post = append([]string{"-vf", vf, "-c:v", enc}, post...)
	post = append(post, "-b:v", kbps, "-maxrate", kbps, "-bufsize", buf, "-g", strconv.Itoa(gop), "-bf", "0")
	return pre, post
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
		pre, post := encoderArgs(enc, stream.VideoParams{FPS: 30, BitrateKbps: 2000}, 30)
		args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, pre...)
		args = append(args, "-f", "lavfi", "-i", "color=black:s=640x360:r=30", "-frames:v", "5")
		args = append(args, post...)
		args = append(args, "-f", "null", "-")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := exec.CommandContext(ctx, ffmpeg, args...).Run()
		cancel()
		if err == nil {
			return enc
		}
	}
	return "libx264"
}

type ffmpegVideo struct {
	cfg    FFmpegConfig
	params stream.VideoParams
	out    chan *encodedFrame
	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	cmd         *exec.Cmd
	lastKey     time.Time
	lastRestart time.Time
	restarting  bool
	err         error
}

func startFFmpegVideo(cfg FFmpegConfig, p stream.VideoParams) (*ffmpegVideo, error) {
	if _, err := captureArgs(cfg.Capture, p.FPS); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	v := &ffmpegVideo{cfg: cfg, params: p, out: make(chan *encodedFrame, 8), ctx: ctx, cancel: cancel}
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
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if now.Sub(v.lastKey) < 500*time.Millisecond || now.Sub(v.lastRestart) < 2*time.Second || v.cmd == nil {
		return
	}
	if gop := v.cfg.GOP; gop > 0 && gop-now.Sub(v.lastKey) < time.Second {
		return // a periodic keyframe is coming anyway
	}
	v.lastRestart = now
	v.restarting = true
	v.cfg.Logf("host: restarting encoder for a keyframe")
	v.cmd.Process.Kill()
}

func (v *ffmpegVideo) args() []string {
	in, _ := captureArgs(v.cfg.Capture, v.params.FPS)
	gop := int(v.cfg.GOP.Seconds() * float64(v.params.FPS))
	if gop <= 0 {
		gop = 100000
	}
	pre, post := encoderArgs(v.cfg.Encoder, v.params, gop)
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer"}
	args = append(args, pre...)
	args = append(args, in...)
	args = append(args, post...)
	return append(args, "-an", "-f", "flv", "-flvflags", "no_duration_filesize", "-flush_packets", "1", "pipe:1")
}

func (v *ffmpegVideo) run() {
	defer close(v.out)
	failures := 0
	for v.ctx.Err() == nil {
		start := time.Now()
		err := v.runOnce()
		if v.ctx.Err() != nil {
			return
		}
		v.mu.Lock()
		restarting := v.restarting
		v.restarting = false
		v.mu.Unlock()
		if restarting {
			continue
		}
		if time.Since(start) > 10*time.Second {
			failures = 0
		}
		failures++
		v.cfg.Logf("host: video encoder stopped: %v", err)
		if failures >= 3 {
			v.mu.Lock()
			v.err = fmt.Errorf("video capture failed: %v", err)
			v.mu.Unlock()
			return
		}
		select {
		case <-v.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (v *ffmpegVideo) runOnce() error {
	args := v.args()
	cmd := exec.CommandContext(v.ctx, v.cfg.Path, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	v.cfg.Logf("host: %s %s", v.cfg.Path, strings.Join(args, " "))
	if err := cmd.Start(); err != nil {
		return err
	}
	v.mu.Lock()
	v.cmd = cmd
	v.mu.Unlock()
	readErr := v.pump(stdout)
	cmd.Process.Kill()
	waitErr := cmd.Wait()
	v.mu.Lock()
	v.cmd = nil
	v.mu.Unlock()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return errors.New(msg)
	}
	if waitErr != nil {
		return waitErr
	}
	return readErr
}

func (v *ffmpegVideo) pump(r io.Reader) error {
	fr, err := newFLVReader(r)
	if err != nil {
		return err
	}
	for {
		f, err := fr.Next()
		if err != nil {
			return err
		}
		if f.key {
			v.mu.Lock()
			v.lastKey = time.Now()
			v.mu.Unlock()
		}
		select {
		case v.out <- &encodedFrame{key: f.key, data: f.data}:
		case <-v.ctx.Done():
			return nil
		}
	}
}

// ---- audio ----

// AudioSource produces Opus packets (48 kHz stereo, 10 ms).
type AudioSource interface {
	Packets() <-chan []byte
	Close()
}

func audioArgs(spec string) ([]string, error) {
	switch spec {
	case "", "off":
		return nil, nil
	case "auto":
		if runtime.GOOS == "linux" {
			return []string{"-f", "pulse", "-fragment_size", "3840", "-i", "@DEFAULT_MONITOR@"}, nil
		}
		return nil, nil
	case "test":
		return []string{"-re", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000"}, nil
	}
	return splitArgs(spec), nil
}

type ffmpegAudio struct {
	out    chan []byte
	cancel context.CancelFunc
}

func startFFmpegAudio(path, spec string, logf func(string, ...any)) (*ffmpegAudio, error) {
	in, err := audioArgs(spec)
	if err != nil || in == nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &ffmpegAudio{out: make(chan []byte, 64), cancel: cancel}
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-fflags", "nobuffer"}
	args = append(args, in...)
	args = append(args, "-vn", "-ac", "2", "-ar", "48000", "-c:a", "libopus", "-b:a", "128k",
		"-application", "lowdelay", "-frame_duration", "10",
		"-f", "ogg", "-page_duration", "10000", "-flush_packets", "1", "pipe:1")
	go func() {
		defer close(a.out)
		for fails := 0; ctx.Err() == nil && fails < 3; fails++ {
			cmd := exec.CommandContext(ctx, path, args...)
			var stderr bytes.Buffer
			cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
			stdout, _ := cmd.StdoutPipe()
			if err := cmd.Start(); err != nil {
				logf("host: audio: %v", err)
				return
			}
			start := time.Now()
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
			cmd.Wait()
			if ctx.Err() != nil {
				return
			}
			if time.Since(start) > 10*time.Second {
				fails = 0
			}
			logf("host: audio capture stopped: %s", strings.TrimSpace(stderr.String()))
			time.Sleep(time.Second)
		}
	}()
	return a, nil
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
