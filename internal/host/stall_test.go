//go:build !windows

package host

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/stream"
)

// A capture that goes silent is started again.
func TestCaptureStall(t *testing.T) {
	dir := t.TempDir()
	for i, w := range []int{16, 32} {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, 16)), nil); err != nil {
			t.Fatal(err)
		}
		// The second one completes the first picture for the splitter.
		os.WriteFile(filepath.Join(dir, fmt.Sprint(i+1)), bytes.Repeat(b.Bytes(), 2), 0o600)
	}
	fake := filepath.Join(dir, "ffmpeg")
	script := fmt.Sprintf("#!/bin/sh\ncd '%s'\nif [ -e ran ]; then cat 2; else touch ran; cat 1; fi\nexec sleep 60\n", dir)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	v, err := startFFmpegJPEG(FFmpegConfig{Path: fake, Capture: "-i test", Logf: t.Logf}, stream.VideoParams{Codec: "jpeg", FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	timeout := time.After(stallTimeout + 7*time.Second)
	for {
		select {
		case f := <-v.Frames():
			c, err := jpeg.DecodeConfig(bytes.NewReader(f.data))
			if err != nil {
				t.Fatal(err)
			}
			if c.Width == 32 {
				return
			}
		case <-timeout:
			t.Fatal("the capture was not started again")
		}
	}
}
