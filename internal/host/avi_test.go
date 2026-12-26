package host

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/xyt10/remote/internal/decode"
)

// What ffmpeg writes is taken apart picture by picture.
func TestAVIReader(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	for codec, enc := range map[string]string{"hevc": "libx265", "av1": "libaom-av1"} {
		out, _ := exec.Command(ff, "-hide_banner", "-encoders").Output()
		if !strings.Contains(string(out), enc) {
			t.Logf("no %s", enc)
			continue
		}
		for _, global := range []bool{false, true} { // parameter sets only in the header
			args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s=322x182:r=30", "-frames:v", "9", "-g", "4", "-bf", "0"}
			if codec == "hevc" {
				args = append(args, "-pix_fmt", "yuv420p", "-c:v", enc, "-preset", "ultrafast", "-tune", "zerolatency", "-x265-params", "log-level=error:scenecut=0")
			} else {
				args = append(args, "-pix_fmt", "yuv420p", "-c:v", enc, "-usage", "realtime", "-cpu-used", "8", "-lag-in-frames", "0", "-keyint_min", "4")
			}
			if global {
				args = append(args, "-flags", "+global_header")
			}
			var stderr bytes.Buffer
			cmd := exec.Command(ff, append(args, "-f", "avi", "-flush_packets", "1", "pipe:1")...)
			cmd.Stderr = &stderr
			b, err := cmd.Output()
			if err != nil {
				t.Errorf("%s: %v %s", codec, err, stderr.String())
				continue
			}
			r, err := newAVIReader(bytes.NewReader(b), codec)
			if err != nil {
				t.Fatal(err)
			}
			var keys string
			for {
				f, err := r.Next()
				if err != nil {
					break
				}
				k := "."
				if f.key {
					k = "K"
					if kind := decode.Kind(f.data); kind != codec {
						t.Errorf("a keyframe of %s looks like %q", codec, kind)
					}
					if _, complete := decode.Keyframe(codec, f.data); !complete {
						t.Errorf("%s: a keyframe without parameter sets", codec)
					}
				}
				keys += k
			}
			if keys != "K...K...K" {
				t.Errorf("%s: pictures %q", codec, keys)
			}
		}
	}
}
