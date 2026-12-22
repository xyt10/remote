package host

import (
	"os/exec"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// An encoder that stops working is replaced, not the end of the stream.
func TestEncoderFallback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	cfg := FFmpegConfig{Path: ff, Capture: "test", Encoder: "h264_nvenc", GOP: time.Second, Logf: testLogf(t)}
	v, err := startFFmpegVideo(cfg, stream.VideoParams{Codec: "h264", FPS: 10, BitrateKbps: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	select {
	case f := <-v.Frames():
		if f == nil {
			t.Fatal(v.Err())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no picture")
	}
}
