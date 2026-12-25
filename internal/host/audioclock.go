package host

import "time"

// audioClock tells when to feed silence to the encoder. Systems deliver no
// sound while nothing plays, but sometimes they are only late: then the sound
// comes after all, and must not make the whole thing longer than it took.
type audioClock struct {
	until time.Time // there is sound or silence up to here
	last  time.Time // when sound came
}

const (
	audioGap   = 60 * time.Millisecond  // no sound for so long: nothing plays
	audioDrift = 500 * time.Millisecond // the most to catch up, or to be ahead
)

func newAudioClock(now time.Time) *audioClock { return &audioClock{until: now, last: now} }

// sound notes sound of this length.
func (c *audioClock) sound(now time.Time, d time.Duration) {
	c.last = now
	c.until = c.until.Add(d)
	// The sound card has a clock of its own.
	if t := now.Add(-audioGap); c.until.Before(t) {
		c.until = t
	}
	if t := now.Add(audioDrift); c.until.After(t) {
		c.until = t
	}
}

// silence reports whether to feed silence of this length now.
func (c *audioClock) silence(now time.Time, d time.Duration) bool {
	if now.Sub(c.last) < audioGap {
		return false
	}
	if t := now.Add(-audioDrift); c.until.Before(t) {
		c.until = t // the encoder did not take anything: go on from here
	}
	if c.until.Add(d).After(now) {
		return false
	}
	c.until = c.until.Add(d)
	return true
}
