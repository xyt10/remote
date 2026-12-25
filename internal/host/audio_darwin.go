//go:build darwin

package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// System audio on macOS. macOS 13 and later can record what the computer
// plays through ScreenCaptureKit, with the Screen Recording permission the
// host needs anyway. Older versions have no API for it and need a loopback
// driver (BlackHole and the like), which we look for among ffmpeg's
// AVFoundation audio inputs.

func platformAudio(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
	if err := loadSCK(); err == nil {
		return &audioInput{open: func(ctx context.Context) (io.ReadCloser, []string, error) {
			return startSCKAudio(ctx, logf)
		}}, nil
	}
	return loopbackDevice(ffmpeg, logf)
}

// SystemAudioBuiltIn tells whether system audio works without a driver.
func SystemAudioBuiltIn() bool { return loadSCK() == nil }

var loopbackNames = []string{"blackhole", "loopback audio", "soundflower", "background music", "ishowu"}

var avDeviceLine = regexp.MustCompile(`\[(\d+)\] (.+)$`)

func loopbackDevice(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// ffmpeg lists devices on stderr and then fails; that is expected.
	out, _ := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	inAudio := false
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "audio devices:") {
			inAudio = true
			continue
		}
		if !inAudio {
			continue
		}
		m := avDeviceLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		name := strings.ToLower(m[2])
		for _, want := range loopbackNames {
			if strings.Contains(name, want) {
				logf("host: capturing audio from %q", m[2])
				return &audioInput{args: []string{"-f", "avfoundation", "-i", ":" + m[1]}}, nil
			}
		}
	}
	logf("host: no loopback audio device found. Run `remote setup` to install BlackHole, then " +
		"create a Multi-Output Device with your speakers + BlackHole in Audio MIDI Setup and select it as output; or pass -audio")
	return nil, nil
}

// ---- ScreenCaptureKit ----

type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

// AudioStreamBasicDescription
type audioFormat struct {
	Rate                                                      float64
	ID, Flags, BytesPerPacket, FramesPerPacket, BytesPerFrame uint32
	Channels, Bits, _                                         uint32
}

type audioBuffer struct {
	Channels, Size uint32
	Data           uintptr
}

type audioBufferList struct {
	N       uint32
	_       uint32
	Buffers [8]audioBuffer
}

var (
	sckOnce sync.Once
	sckErr  error

	sckOutputClass objc.Class

	dispatchQueueCreate func(label string, attr uintptr) uintptr
	dispatchRelease     func(q uintptr)
	cmGetFormat         func(sbuf uintptr) uintptr
	cmGetASBD           func(desc uintptr) *audioFormat
	cmGetNumSamples     func(sbuf uintptr) int64
	cmGetBufferList     func(sbuf uintptr, need *uintptr, list *audioBufferList, size uintptr, a1, a2 uintptr, flags uint32, block *uintptr) int32

	// Streams by their output object, which is all a callback gets.
	sckMu      sync.Mutex
	sckStreams = map[objc.ID]*sckAudio{}
)

func sel(name string) objc.SEL { return objc.RegisterName(name) }

func loadSCK() error {
	sckOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				sckErr = fmt.Errorf("ScreenCaptureKit: %v", r)
			}
		}()
		if sckErr = loadCG(); sckErr != nil {
			return
		}
		if sckErr = loadAppKit(); sckErr != nil {
			return
		}
		const rtld = purego.RTLD_NOW | purego.RTLD_GLOBAL
		if _, err := purego.Dlopen("/System/Library/Frameworks/ScreenCaptureKit.framework/ScreenCaptureKit", rtld); err != nil {
			sckErr = err
			return
		}
		cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", rtld)
		if err != nil {
			sckErr = err
			return
		}
		sys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", rtld)
		if err != nil {
			sckErr = err
			return
		}
		cfg := objc.GetClass("SCStreamConfiguration")
		if cfg == 0 || !objc.Send[bool](objc.ID(cfg), sel("instancesRespondToSelector:"), sel("setCapturesAudio:")) {
			sckErr = errors.New("this macOS version cannot record system audio (needs 13 or later)")
			return
		}
		purego.RegisterLibFunc(&dispatchQueueCreate, sys, "dispatch_queue_create")
		purego.RegisterLibFunc(&dispatchRelease, sys, "dispatch_release")
		purego.RegisterLibFunc(&cmGetFormat, cm, "CMSampleBufferGetFormatDescription")
		purego.RegisterLibFunc(&cmGetASBD, cm, "CMAudioFormatDescriptionGetStreamBasicDescription")
		purego.RegisterLibFunc(&cmGetNumSamples, cm, "CMSampleBufferGetNumSamples")
		purego.RegisterLibFunc(&cmGetBufferList, cm, "CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer")

		var protocols []*objc.Protocol
		for _, name := range []string{"SCStreamOutput", "SCStreamDelegate"} {
			if p := objc.GetProtocol(name); p != nil {
				protocols = append(protocols, p)
			}
		}
		sckOutputClass, sckErr = objc.RegisterClass("RemoteAudioOutput", objc.GetClass("NSObject"), protocols, nil, []objc.MethodDef{
			{Cmd: sel("stream:didOutputSampleBuffer:ofType:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, sbuf uintptr, typ int) {
				if s := sckStream(self); s != nil && typ == scStreamOutputTypeAudio {
					s.samples(sbuf)
				}
			}},
			{Cmd: sel("stream:didStopWithError:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, err objc.ID) {
				if s := sckStream(self); s != nil {
					s.stopped(fmt.Errorf("system audio capture ended: %w", nsError(err)))
				}
			}},
		})
	})
	return sckErr
}

const scStreamOutputTypeAudio = 1

func sckStream(out objc.ID) *sckAudio {
	sckMu.Lock()
	defer sckMu.Unlock()
	return sckStreams[out]
}

func nsError(err objc.ID) error {
	if err == 0 {
		return errors.New("unknown error")
	}
	return errors.New(objc.Send[string](err.Send(sel("localizedDescription")), sel("UTF8String")))
}

type sckAudio struct {
	pcm  chan []byte // interleaved stereo float32
	mu   sync.Mutex
	err  error
	done chan struct{} // closed with err set
	logf func(string, ...any)

	buffers, bad int     // only touched on the capture queue
	peak         float32 // likewise
}

func (s *sckAudio) stopped(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
		close(s.done)
	}
}

// samples runs on the capture queue for every audio buffer.
func (s *sckAudio) samples(sbuf uintptr) {
	s.buffers++
	n := int(cmGetNumSamples(sbuf))
	desc := cmGetFormat(sbuf)
	if n <= 0 || desc == 0 {
		return
	}
	f := cmGetASBD(desc)
	const isFloat = 1
	if f == nil || f.Bits != 32 || f.Flags&isFloat == 0 || f.Channels == 0 {
		s.stopped(errors.New("unexpected system audio format"))
		return
	}
	var list audioBufferList
	var block, size uintptr
	// The size has to be exactly what the buffer needs, not more.
	r := cmGetBufferList(sbuf, &size, nil, 0, 0, 0, 0, nil)
	if r == 0 && size > unsafe.Sizeof(list) {
		s.stopped(fmt.Errorf("system audio has too many channels (%d)", f.Channels))
		return
	}
	if r == 0 {
		r = cmGetBufferList(sbuf, nil, &list, size, 0, 0, 0, &block)
	}
	if r != 0 {
		if s.bad++; s.bad == 1 {
			s.logf("host: system audio: cannot read a buffer (error %d)", r)
		}
		return
	}
	defer cfRelease(block)
	// Channels come one after the other, or interleaved in one buffer.
	channel := func(c int) (data []float32, step int) {
		if list.N > 1 {
			b := list.Buffers[min(c, int(list.N)-1, len(list.Buffers)-1)]
			return floats(b), 1
		}
		b := list.Buffers[0]
		ch := max(int(b.Channels), 1)
		d := floats(b)
		return d[min(c, ch-1, len(d)):], ch
	}
	l, ls := channel(0)
	rt, rs := channel(1)
	if s.buffers == 1 {
		s.logf("host: system audio: %.0f Hz, %d channels, flags %#x, %d samples in %d buffers of %d bytes",
			f.Rate, f.Channels, f.Flags, n, list.N, list.Buffers[0].Size)
	}
	for _, x := range l {
		s.peak = max(s.peak, x)
	}
	out := make([]byte, 0, n*8)
	for i := 0; i < n && i*ls < len(l) && i*rs < len(rt); i++ {
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(l[i*ls]))
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(rt[i*rs]))
	}
	select {
	case s.pcm <- out:
	default: // never hold up the capture queue
	}
}

func floats(b audioBuffer) []float32 {
	if b.Data == 0 {
		return nil
	}
	return unsafe.Slice(*(**float32)(unsafe.Pointer(&b.Data)), int(b.Size/4))
}

// awaitBlock waits for a completion handler.
func awaitBlock(ctx context.Context, what string, c <-chan error) error {
	select {
	case err := <-c:
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return fmt.Errorf("%s: no answer from macOS", what)
	}
}

// errorBlock makes a completion handler that takes an NSError.
func errorBlock() (objc.Block, <-chan error) {
	c := make(chan error, 1)
	return objc.NewBlock(func(_ objc.Block, e objc.ID) {
		var err error
		if e != 0 {
			err = nsError(e)
		}
		select {
		case c <- err:
		default:
		}
	}), c
}

func startSCKAudio(ctx context.Context, logf func(string, ...any)) (io.ReadCloser, []string, error) {
	const rate = 48000
	runtime.LockOSThread() // autorelease pools belong to a thread
	defer runtime.UnlockOSThread()
	pool := autoreleasePush()
	defer autoreleasePop(pool)

	// What can be captured: we only need any display to hang the stream on.
	var content objc.ID
	got := make(chan error, 1)
	cb := objc.NewBlock(func(_ objc.Block, c, e objc.ID) {
		if c == 0 {
			got <- nsError(e)
			return
		}
		content = c.Send(sel("retain"))
		got <- nil
	})
	defer cb.Release()
	objc.ID(objc.GetClass("SCShareableContent")).Send(sel("getShareableContentWithCompletionHandler:"), cb)
	if err := awaitBlock(ctx, "system audio", got); err != nil {
		return nil, nil, err
	}
	defer content.Send(sel("release"))
	displays := content.Send(sel("displays"))
	if objc.Send[uint64](displays, sel("count")) == 0 {
		return nil, nil, errors.New("system audio: no display")
	}
	filter := objc.ID(objc.GetClass("SCContentFilter")).Send(sel("alloc")).Send(sel("initWithDisplay:excludingWindows:"),
		displays.Send(sel("objectAtIndex:"), uint64(0)), objc.ID(objc.GetClass("NSArray")).Send(sel("array")))
	defer filter.Send(sel("release"))
	cfg := objc.ID(objc.GetClass("SCStreamConfiguration")).Send(sel("new"))
	defer cfg.Send(sel("release"))
	cfg.Send(sel("setCapturesAudio:"), true)
	cfg.Send(sel("setSampleRate:"), int64(rate))
	cfg.Send(sel("setChannelCount:"), int64(2))
	// The stream insists on a picture too; make it cost nothing.
	cfg.Send(sel("setWidth:"), uint64(2))
	cfg.Send(sel("setHeight:"), uint64(2))
	cfg.Send(sel("setMinimumFrameInterval:"), cmTime{Value: 1, Timescale: 1, Flags: 1})

	s := &sckAudio{logf: logf, pcm: make(chan []byte, 64), done: make(chan struct{})}
	out := objc.ID(sckOutputClass).Send(sel("new"))
	sckMu.Lock()
	sckStreams[out] = s
	sckMu.Unlock()
	queue := dispatchQueueCreate("remote.audio", 0)
	st := objc.ID(objc.GetClass("SCStream")).Send(sel("alloc")).Send(sel("initWithFilter:configuration:delegate:"), filter, cfg, out)
	cleanup := func() {
		sckMu.Lock()
		delete(sckStreams, out)
		sckMu.Unlock()
		st.Send(sel("release"))
		out.Send(sel("release"))
		dispatchRelease(queue)
	}
	var nsErr objc.ID
	if !objc.Send[bool](st, sel("addStreamOutput:type:sampleHandlerQueue:error:"), out, int64(scStreamOutputTypeAudio), queue, &nsErr) {
		err := nsError(nsErr)
		cleanup()
		return nil, nil, fmt.Errorf("system audio: %w", err)
	}
	started, startErr := errorBlock()
	defer started.Release()
	st.Send(sel("startCaptureWithCompletionHandler:"), started)
	if err := awaitBlock(ctx, "system audio", startErr); err != nil {
		cleanup()
		return nil, nil, err
	}
	logf("host: capturing system audio (ScreenCaptureKit, %d Hz)", rate)

	pr, pw := io.Pipe()
	go func() {
		err := s.pump(ctx, pw, rate)
		pw.CloseWithError(err)
		stopped, stopErr := errorBlock()
		st.Send(sel("stopCaptureWithCompletionHandler:"), stopped)
		awaitBlock(context.Background(), "stop", stopErr)
		stopped.Release()
		cleanup()
		logf("host: system audio ended: %d buffers, %d unreadable, peak %.3f", s.buffers, s.bad, s.peak)
	}()
	return pr, []string{"-f", "f32le", "-ar", fmt.Sprint(rate), "-ac", "2", "-i", "pipe:0"}, nil
}

// pump writes the samples, and silence whenever macOS delivers nothing, so
// the encoder keeps a steady clock.
func (s *sckAudio) pump(ctx context.Context, w io.Writer, rate int) error {
	silence := make([]byte, rate/50*8) // 20 ms
	clock := newAudioClock(time.Now())
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.done:
			return s.err
		case b := <-s.pcm:
			if _, err := w.Write(b); err != nil {
				return err
			}
			clock.sound(time.Now(), time.Duration(len(b)/8)*time.Second/time.Duration(rate))
		case <-t.C:
			for len(s.pcm) == 0 && clock.silence(time.Now(), 20*time.Millisecond) {
				if _, err := w.Write(silence); err != nil {
					return err
				}
			}
		}
	}
}
