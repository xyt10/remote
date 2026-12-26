package decode

import (
	"testing"
	"time"
)

func TestTweaks(t *testing.T) {
	for _, codec := range []string{"hevc", "av1", "h264"} {
		frames := testStream(t, codec)
		for _, tweak := range []string{"", "aud", "lowint", "lowbool", "threads", "aud lowint", "aud threads", "aud lowint threads"} {
			n := 0
			d, err := newSystem(codec, Options{Simple: true, Logf: t.Logf, Out: func(*Picture) { n++ }})
			if err != nil {
				t.Logf("%s: %v", codec, err)
				break
			}
			d.(*mfDecoder).tweak = tweak
			var lag []int
			var took []time.Duration
			for i, f := range frames {
				start := time.Now()
				if err := d.Decode(f, int64(i)); err != nil {
					t.Logf("frame %d: %v", i, err)
				}
				lag, took = append(lag, i+1-n), append(took, time.Since(start).Round(100*time.Microsecond))
			}
			t.Logf("%s %q: behind by %v, %v", codec, tweak, lag, took)
			d.Close()
		}
	}
}
