package decode

import (
	"image"
	"math"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testStream has ffmpeg encode pictures with a red, a green and a blue part.
func testStream(t testing.TB, args ...string) (frames [][]byte) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	a := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=0x202020:s=1366x770:r=30:d=1",
		"-vf", "drawbox=0:0:300:300:c=red:t=fill,drawbox=400:0:300:300:c=lime:t=fill,drawbox=800:0:300:300:c=blue:t=fill,drawbox=0:400:300:300:c=white:t=fill,scale=out_color_matrix=bt709:out_range=tv,format=yuv420p"}
	a = append(a, args...)
	out, err := exec.Command(ff, append(a, "-frames:v", "12", "-f", "h264", "-")...).Output()
	if err != nil {
		t.Fatalf("ffmpeg: %v", err)
	}
	var cur []byte
	nals(out, func(n []byte) {
		if n[0]&0x1f == 9 {
			if cur != nil {
				frames = append(frames, cur)
			}
			cur = nil
		}
		cur = append(append(cur, 0, 0, 0, 1), n...)
	})
	return append(frames, cur)
}

var h264Args = []string{"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "6", "-bf", "0", "-x264-params", "aud=1",
	"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv"}

func near(t *testing.T, img *image.RGBA, x, y int, r, g, b float64) {
	t.Helper()
	c := img.RGBAAt(x, y)
	if math.Abs(float64(c.R)-r) > 12 || math.Abs(float64(c.G)-g) > 12 || math.Abs(float64(c.B)-b) > 12 {
		t.Errorf("colour at %d,%d is %v, want about %v %v %v", x, y, c, r, g, b)
	}
}

func checkColours(t *testing.T, p *Picture) {
	t.Helper()
	img := p.RGBA()
	near(t, img, 150, 150, 255, 0, 0)
	near(t, img, 550, 150, 0, 255, 0)
	near(t, img, 950, 150, 0, 0, 255)
	near(t, img, 150, 550, 255, 255, 255)
	near(t, img, 1355, 760, 32, 32, 32)
}

func TestH264(t *testing.T) {
	frames := testStream(t, h264Args...)
	if len(frames) != 12 {
		t.Fatalf("%d frames", len(frames))
	}
	sps, ok := ParseSPS(frames[0])
	if !ok || sps.W != 1366 || sps.H != 770 || sps.CodedH != 784 || sps.BT601 || sps.Full {
		t.Fatalf("SPS %+v %v", sps, ok)
	}
	ff, _ := exec.LookPath("ffmpeg")
	for _, which := range []string{"system", "ffmpeg"} {
		t.Run(which, func(t *testing.T) {
			var mu sync.Mutex
			var got []*Picture
			var at []time.Time
			o := Options{Logf: t.Logf, FFmpeg: ff, Out: func(p *Picture) {
				mu.Lock()
				defer mu.Unlock()
				got, at = append(got, p), append(at, time.Now())
			}}
			var d Decoder
			var err error
			if which == "system" {
				d, err = newSystem(o)
				if err == errNoSystem {
					t.Skip(err)
				}
			} else {
				d, err = newFFmpeg(o)
			}
			if err != nil {
				t.Fatal(err)
			}
			count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
			for i, f := range frames {
				start := time.Now()
				if err := d.Decode(f, int64(i*1000)); err != nil {
					t.Fatal(err)
				}
				// Every picture comes without another frame pushing it out.
				for count() <= i && time.Since(start) < 5*time.Second {
					time.Sleep(200 * time.Microsecond)
				}
				if count() != i+1 {
					t.Fatalf("%d pictures after %d frames", count(), i+1)
				}
				if i == 0 || i == len(frames)-1 {
					t.Logf("frame %d took %v", i, at[i].Sub(start))
				}
			}
			t.Log(d.Name())
			d.Close()
			if len(got) != len(frames) {
				t.Fatalf("%d pictures", len(got))
			}
			for i, p := range got {
				if p.W != 1366 || p.H != 770 || p.PTS != int64(i*1000) || p.BT601 || p.Full {
					t.Fatalf("picture %d: %dx%d at %d, 601 %v, full %v", i, p.W, p.H, p.PTS, p.BT601, p.Full)
				}
			}
			checkColours(t, got[0])
			checkColours(t, got[11])
		})
	}
}

// Frames that arrive all at once must not put it behind.
func TestFFmpegBurst(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	frames := testStream(t, h264Args...)
	for range 5 {
		var n atomic.Int32
		d, err := newFFmpeg(Options{Logf: t.Logf, FFmpeg: ff, Out: func(*Picture) { n.Add(1) }})
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range frames {
			if err := d.Decode(f, int64(i)); err != nil {
				t.Fatal(err)
			}
		}
		for end := time.Now().Add(10 * time.Second); int(n.Load()) < len(frames) && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if int(n.Load()) != len(frames) {
			t.Errorf("%d pictures of %d", n.Load(), len(frames))
		}
		d.Close()
	}
}

func TestJPEG(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	for _, format := range []string{"yuvj420p", "yuvj422p", "yuvj444p"} {
		b, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=0x202020:s=1366x770",
			"-vf", "drawbox=0:0:300:300:c=red:t=fill,drawbox=400:0:300:300:c=lime:t=fill,drawbox=800:0:300:300:c=blue:t=fill,drawbox=0:400:300:300:c=white:t=fill,format="+format,
			"-frames:v", "1", "-c:v", "mjpeg", "-thread_type", "slice", "-threads", "4", "-q:v", "2", "-f", "mjpeg", "-").Output()
		if err != nil {
			t.Fatal(err)
		}
		var got *Picture
		d, _ := New("jpeg", Options{Out: func(p *Picture) { got = p }})
		if err := d.Decode(b, 7); err != nil {
			t.Fatal(err)
		}
		if got.W != 1366 || got.H != 770 || got.PTS != 7 {
			t.Fatalf("%+v", got)
		}
		checkColours(t, got)
	}
}
