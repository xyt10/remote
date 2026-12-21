//go:build darwin

package host

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// macOS has no API for capturing system output without a virtual audio
// device (Sunshine has the same requirement). We look for a common loopback
// driver among ffmpeg's AVFoundation audio inputs.
var loopbackNames = []string{"blackhole", "loopback audio", "soundflower", "background music", "ishowu"}

var avDeviceLine = regexp.MustCompile(`\[(\d+)\] (.+)$`)

func platformAudio(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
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
	logf("host: no loopback audio device found. Install BlackHole (https://github.com/ExistentialAudio/BlackHole), " +
		"create a Multi-Output Device with your speakers + BlackHole in Audio MIDI Setup and select it as output; or pass -audio")
	return nil, nil
}
