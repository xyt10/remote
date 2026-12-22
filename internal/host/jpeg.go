package host

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/kbinani/screenshot"

	"github.com/xyt10/remote/internal/stream"
)

// nativeScreenshot tells whether the screenshot package can capture here.
// On macOS it needs cgo, and release builds have none, so the JPEG codec
// captures through ffmpeg there instead (startFFmpegJPEG).
const nativeScreenshot = runtime.GOOS != "darwin"

// jpegVideo is the dependency free fallback: it grabs the screen with
// platform APIs (no ffmpeg needed) or draws a test pattern, and sends every
// frame as an independent JPEG. It uses more bandwidth than H.264 but needs
// nothing installed and every frame is a keyframe.
type jpegVideo struct {
	out    chan *encodedFrame
	cancel context.CancelFunc
	mu     sync.Mutex
	err    error
}

// captureRect is the part of the desktop the JPEG codec grabs: a monitor,
// or by default the primary one (Windows) or the whole X screen (Linux,
// matching the absolute pointer).
func captureRect(d *display) (image.Rectangle, bool) {
	if d != nil {
		return image.Rect(d.X, d.Y, d.X+d.W, d.Y+d.H), true
	}
	if ds := listDisplays(); !defaultIsPrimary && len(ds) > 0 {
		return ds[0].desk, true
	}
	return image.Rectangle{}, false
}

func startJPEGVideo(p stream.VideoParams, test bool, d *display, notice func(string), logf func(string, ...any)) *jpegVideo {
	ctx, cancel := context.WithCancel(context.Background())
	v := &jpegVideo{out: make(chan *encodedFrame, 2), cancel: cancel}
	fps := p.FPS
	if fps <= 0 || fps > 60 {
		fps = 30
	}
	q := p.Quality
	if q <= 0 || q > 100 {
		q = 70
	}
	go func() {
		defer close(v.out)
		t := time.NewTicker(time.Second / time.Duration(fps))
		defer t.Stop()
		var buf bytes.Buffer
		n, failures := 0, 0
		// Which desktop is captured is a property of the OS thread. The
		// thread is not reused: it ends with this goroutine.
		runtime.LockOSThread()
		var follow desktopFollower
		defer follow.close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			var img image.Image
			if test {
				img = testPattern(n, 1280, 720)
			} else {
				if !waitForDesktop(ctx, notice) {
					return
				}
				follow.sync()
				var shot *image.RGBA
				var err error
				if r, ok := captureRect(d); ok {
					shot, err = screenshot.CaptureRect(r)
				} else {
					shot, err = screenshot.CaptureDisplay(0)
				}
				if err != nil {
					// Expected for a moment while the resolution or the
					// desktop (lock screen, UAC prompt) changes.
					if failures++; failures < 10 {
						select {
						case <-ctx.Done():
							return
						case <-time.After(300 * time.Millisecond):
						}
						continue
					}
					v.mu.Lock()
					v.err = err
					v.mu.Unlock()
					logf("host: screen capture failed: %v", err)
					return
				}
				failures = 0
				img = shot
			}
			n++
			img = downscale(img, p.Width, p.Height)
			buf.Reset()
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
				continue
			}
			select {
			case v.out <- &encodedFrame{key: true, data: append([]byte(nil), buf.Bytes()...), at: time.Now()}:
			default: // sender is behind, skip this frame
			}
		}
	}()
	return v
}

func (v *jpegVideo) Frames() <-chan *encodedFrame { return v.out }
func (v *jpegVideo) RequestKeyframe()             {}
func (v *jpegVideo) Close()                       { v.cancel() }
func (v *jpegVideo) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// downscale shrinks img to fit in w x h (nearest neighbour; cheap).
func downscale(img image.Image, w, h int) image.Image {
	b := img.Bounds()
	if w <= 0 || h <= 0 || (b.Dx() <= w && b.Dy() <= h) {
		return img
	}
	scale := min(float64(w)/float64(b.Dx()), float64(h)/float64(b.Dy()))
	nw, nh := int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	src, ok := img.(*image.RGBA)
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + y*b.Dy()/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + x*b.Dx()/nw
			if ok {
				i := src.PixOffset(sx, sy)
				copy(dst.Pix[dst.PixOffset(x, y):], src.Pix[i:i+4])
			} else {
				dst.Set(x, y, img.At(sx, sy))
			}
		}
	}
	return dst
}

// testPattern draws colour bars, a moving box and a binary frame counter.
func testPattern(n, w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bars := []color.RGBA{{235, 235, 235, 255}, {235, 235, 16, 255}, {16, 235, 235, 255}, {16, 235, 16, 255}, {235, 16, 235, 255}, {235, 16, 16, 255}, {16, 16, 235, 255}, {16, 16, 16, 255}}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bars[x*len(bars)/w]
			if y > h*2/3 {
				g := uint8(x * 255 / w)
				c = color.RGBA{g, g, g, 255}
			}
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, 255
		}
	}
	box := 120
	bx := (n * 8) % (w - box)
	by := h/3 - box/2 + int(float64(h/6)*math.Sin(float64(n)/20))
	for y := by; y < by+box; y++ {
		for x := bx; x < bx+box; x++ {
			if y >= 0 && y < h {
				i := img.PixOffset(x, y)
				img.Pix[i], img.Pix[i+1], img.Pix[i+2] = 255, 128, 0
			}
		}
	}
	for bit := 0; bit < 16; bit++ {
		on := n>>(15-bit)&1 == 1
		for y := h - 40; y < h-10; y++ {
			for x := 20 + bit*40; x < 50+bit*40; x++ {
				i := img.PixOffset(x, y)
				v := uint8(40)
				if on {
					v = 250
				}
				img.Pix[i], img.Pix[i+1], img.Pix[i+2] = v, v, v
			}
		}
	}
	return img
}
