package e2e

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/decode"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// The best codec that both sides have is used, and pictures come out at the
// other end.
func TestCodecs(t *testing.T) {
	needFFmpeg(t)
	ff, _ := exec.LookPath("ffmpeg")
	list, _ := exec.Command(ff, "-hide_banner", "-encoders").Output()
	for _, e := range []string{"libx265", "libaom-av1"} {
		if !strings.Contains(string(list), " "+e+" ") {
			t.Skipf("no %s", e)
		}
	}
	for _, c := range []struct {
		name, encoders, ask, want string
		offered                   []string
	}{
		{"av1", "libx264,libx265,libaom-av1", "av1,hevc,h264,jpeg", "av1", []string{"h264", "jpeg", "hevc", "av1"}},
		{"hevc", "libx264,libx265", "av1,hevc,h264,jpeg", "hevc", []string{"h264", "jpeg", "hevc"}},
		{"only h264 there", "libx264", "av1,hevc,h264,jpeg", "h264", []string{"h264", "jpeg"}},
		{"the encoder fails", "libx264,hevc_nosuch", "hevc,h264", "h264", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			h, _, _, url := setupWithCoord(t, ctx, false, 0, func(hc *host.Config) {
				hc.FFmpeg = host.FFmpegConfig{Capture: "test", Encoder: c.encoders, GOP: 2 * time.Second}
			})
			h.SetPassword("correct horse")
			cn, _ := startClient(t, ctx, url, "window")
			waitFor(t, "the host", func() bool { p, ok := cn.FindPeer("desk"); return ok && p.Online })

			pictures := make(chan *decode.Picture, 100)
			var dec decode.Decoder
			var got string
			events := make(chan client.Event, 1000)
			s := client.New(cn, logf(t)).Open(ctx, client.Options{Host: "desk", Video: stream.VideoParams{Codec: c.ask, Width: 640, Height: 360, FPS: 30, BitrateKbps: 3000}},
				client.Handler{Event: func(e client.Event) { events <- e }, Frame: func(f client.Frame) bool {
					if dec == nil {
						if !f.Key {
							return true
						}
						var err error
						got = decode.Kind(f.Data)
						if dec, err = decode.New(got, decode.Options{FFmpeg: ff, Logf: t.Logf, Out: func(p *decode.Picture) {
							select {
							case pictures <- p:
							default:
							}
						}}); err != nil {
							t.Error(err)
							return true
						}
					}
					if err := dec.Decode(f.Data, f.PTS); err != nil {
						t.Error(err)
					}
					return true
				}})
			s.Password("correct horse")
			for n := 0; n < 40; {
				select {
				case e := <-events:
					switch e.Kind {
					case client.EventHello:
						if c.offered != nil && !slices.Equal(e.Hello.Codecs, c.offered) {
							t.Errorf("the host offers %q, want %q", e.Hello.Codecs, c.offered)
						}
					case client.EventError:
						t.Fatal(e.Error)
					}
				case p := <-pictures:
					if n++; p.W != 640 || p.H != 360 {
						t.Fatalf("a picture of %dx%d", p.W, p.H)
					}
					p.Free()
				case <-ctx.Done():
					t.Fatalf("%d pictures of %q", n, got)
				}
			}
			s.Close()
			<-s.Done()
			if dec.Close(); got != c.want {
				t.Errorf("%s was used, not %s", got, c.want)
			}
		})
	}
}
