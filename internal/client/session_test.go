package client

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"github.com/pion/opus"
)

// testdata/tone.opus: a second of 440 Hz as the host encodes it, each packet
// after its length in two bytes.
func TestOpusDecoder(t *testing.T) {
	data, err := os.ReadFile("testdata/tone.opus")
	if err != nil {
		t.Fatal(err)
	}
	d, err := opus.NewDecoderWithOutput(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, 2*5760)
	var left []float64
	packets := 0
	for ; len(data) > 2; packets++ {
		n := int(binary.BigEndian.Uint16(data))
		got, err := d.DecodeToFloat32(data[2:2+n], pcm)
		if err != nil {
			t.Fatalf("packet %d: %v", packets, err)
		}
		if got != 480 {
			t.Errorf("packet %d: %d frames", packets, got)
		}
		for i := 0; i < got; i++ {
			left = append(left, float64(pcm[2*i]))
		}
		data = data[2+n:]
	}
	if packets < 90 || len(left) < 47000 {
		t.Fatalf("%d packets gave %d frames", packets, len(left))
	}
	part := left[9600:43200]
	crossings, sum := 0, 0.0
	for i, v := range part {
		sum += v * v
		if i > 0 && (part[i-1] < 0) != (v < 0) {
			crossings++
		}
	}
	freq, rms := float64(crossings)/2/(float64(len(part))/48000), math.Sqrt(sum/float64(len(part)))
	t.Logf("%d packets, %d frames, %.0f Hz, level %.3f", packets, len(left), freq, rms)
	if math.Abs(freq-440) > 5 || rms < 0.2 || rms > 0.5 {
		t.Errorf("not the tone that went in")
	}
}
