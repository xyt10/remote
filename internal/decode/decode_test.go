package decode

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testStream has ffmpeg encode pictures with a red, a green and a blue part.
func testStream(t testing.TB, codec string) (frames [][]byte) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	if out, _ := exec.Command(ff, "-hide_banner", "-encoders").Output(); !bytes.Contains(out, []byte(" "+testEncoders[codec][0]+" ")) {
		t.Skipf("no %s", testEncoders[codec][0])
	}
	a := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=0x202020:s=1366x770:r=30:d=1",
		"-vf", "drawbox=0:0:300:300:c=red:t=fill,drawbox=400:0:300:300:c=lime:t=fill,drawbox=800:0:300:300:c=blue:t=fill,drawbox=0:400:300:300:c=white:t=fill,scale=out_color_matrix=bt709:out_range=tv,format=yuv420p",
		"-g", "6", "-bf", "0", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv", "-c:v"}
	a = append(a, testEncoders[codec]...)
	format := map[string]string{"h264": "h264", "hevc": "hevc", "av1": "ivf"}[codec]
	cmd := exec.Command(ff, append(a, "-frames:v", "12", "-f", format, "-")...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, stderr.String())
	}
	if codec == "av1" {
		for b := out[32:]; len(b) > 12; {
			n := int(binary.LittleEndian.Uint32(b))
			frames = append(frames, b[12:12+n])
			b = b[12+n:]
		}
		return frames
	}
	var cur []byte
	nals(out, func(n []byte) {
		if codec == "h264" && n[0]&0x1f == 9 || codec == "hevc" && n[0]>>1 == 35 {
			if cur != nil {
				frames = append(frames, cur)
			}
			cur = nil
		}
		cur = append(append(cur, 0, 0, 0, 1), n...)
	})
	return append(frames, cur)
}

var testEncoders = map[string][]string{
	"h264": {"libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "aud=1"},
	"hevc": {"libx265", "-preset", "ultrafast", "-tune", "zerolatency", "-crf", "20", "-x265-params", "aud=1:log-level=error"},
	"av1":  {"libaom-av1", "-usage", "realtime", "-cpu-used", "8", "-lag-in-frames", "0", "-b:v", "8M"},
}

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

func TestVideo(t *testing.T) {
	for codec := range testEncoders {
		t.Run(codec, func(t *testing.T) { testVideo(t, codec) })
	}
}

func testVideo(t *testing.T, codec string) {
	frames := testStream(t, codec)
	if len(frames) != 12 {
		t.Fatalf("%d frames", len(frames))
	}
	if k := Kind(frames[0]); k != codec {
		t.Fatalf("a keyframe looks like %q", k)
	}
	for i, f := range frames {
		if key, complete := Keyframe(codec, f); codec != "h264" && (key != (i%6 == 0) || complete != key) {
			t.Errorf("frame %d: key %v, complete %v", i, key, complete)
		}
	}
	sps, ok := parse(codec, frames[0])
	if !ok || sps.W != 1366 || sps.H != 770 || codec == "h264" && sps.CodedH != 784 || sps.BT601 || sps.Full {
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
				// Windows is asked for them only with a graphics card.
				o.Simple = runtime.GOOS == "windows" && codec != "h264"
				d, err = newSystem(codec, o)
				if errors.Is(err, errNoSystem) {
					t.Skip(err)
				}
			} else {
				d, err = newFFmpeg(codec, o)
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
	frames := testStream(t, "h264")
	for range 5 {
		var n atomic.Int32
		d, err := newFFmpeg("h264", Options{Logf: t.Logf, FFmpeg: ff, Out: func(*Picture) { n.Add(1) }})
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

// What damaged frames say about themselves does no harm.
func TestParseDamaged(t *testing.T) {
	for codec := range testEncoders {
		t.Run(codec, func(t *testing.T) {
			f := testStream(t, codec)[0]
			f = f[:min(len(f), 300)]
			for i := range f {
				for _, v := range []byte{0, 1, 0x7f, 0xff} {
					b := bytes.Clone(f)
					b[i] = v
					parse(codec, b)
					Keyframe(codec, b)
					ParameterSets(codec, b[i:])
					parse(codec, f[:i])
				}
			}
		})
	}
}

func TestHardware(t *testing.T) { t.Logf("the graphics card decodes %q", Hardware()) }

func TestDelimiterLast(t *testing.T) {
	const picture, end = "\x00\x00\x01\x26\x01abc", "\x00\x00\x00\x01\x46\x01\x50"
	for _, in := range []string{picture, "\x00\x00\x00\x01\x46\x01\x50" + picture, "\x00\x00\x01\x46\x01\x50" + picture} {
		data := append(make([]byte, 0, 100), in...)
		if got := string(delimiterLast(data)); got != picture+end {
			t.Errorf("%q: %q", in, got)
		}
		if string(data[:len(in)]) != in || data[:len(in)+1][len(in)] != 0 {
			t.Errorf("%q was changed", in)
		}
	}
}
