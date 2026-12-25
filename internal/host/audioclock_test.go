package host

import (
	"testing"
	"time"
)

// What is sent takes as long as it took, however late the sound comes.
func TestAudioClock(t *testing.T) {
	const ms, length = time.Millisecond, 60 * time.Second
	for _, c := range []struct {
		name  string
		every time.Duration // sound is delivered at these times,
		has   time.Duration // this much
		plays func(at time.Duration) bool
		quiet time.Duration // the most silence that is right
	}{
		{"steady", 10 * ms, 10 * ms, func(time.Duration) bool { return true }, 0},
		{"late now and then", 50 * ms, 50 * ms, func(time.Duration) bool { return true }, 0},
		{"often very late", 200 * ms, 200 * ms, func(time.Duration) bool { return true }, 200 * ms},
		{"nothing plays", 10 * ms, 10 * ms, func(time.Duration) bool { return false }, length},
		{"on and off", 10 * ms, 10 * ms, func(at time.Duration) bool { return at/time.Second%2 == 0 }, length / 2},
		{"slow sound card", 10 * ms, 9990 * time.Microsecond, func(time.Duration) bool { return true }, 0},
		{"fast sound card", 10 * ms, 10010 * time.Microsecond, func(time.Duration) bool { return true }, 0},
	} {
		start := time.Unix(1000, 0)
		clock := newAudioClock(start)
		var sent, quiet time.Duration
		for at := 5 * ms; at <= length; at += 5 * ms {
			now := start.Add(at)
			if at%c.every == 0 && c.plays(at-1) {
				clock.sound(now, c.has)
				sent += c.has
			}
			for clock.silence(now, 10*ms) {
				sent += 10 * ms
				quiet += 10 * ms
			}
		}
		if d := sent - length; d < -100*ms || d > 220*ms {
			t.Errorf("%s: %v sent in %v", c.name, sent, length)
		}
		if quiet > c.quiet {
			t.Errorf("%s: %v of silence", c.name, quiet)
		}
	}
	// Nobody takes the sound for a while: that time is not made up for.
	start := time.Unix(1000, 0)
	clock, n := newAudioClock(start), 0
	for clock.silence(start.Add(10*time.Second), 10*ms) {
		n++
	}
	if n > 50 {
		t.Errorf("%d ms of silence at once", n*10)
	}
}
