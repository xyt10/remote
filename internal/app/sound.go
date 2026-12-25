//go:build windows || darwin || desktop

package app

import (
	"encoding/binary"
	"math"
	"sync"
	"time"

	"github.com/ebitengine/oto/v3"
)

var (
	soundOnce sync.Once
	soundCtx  *oto.Context
	soundErr  error
)

// player plays samples as they come: 48 kHz stereo.
type player struct {
	p *oto.Player

	mu      sync.Mutex
	buf     []float32
	waiting bool // for enough to start with
}

const (
	soundStart = 48000 * 2 * 35 / 1000  // samples kept against jitter
	soundMost  = 48000 * 2 * 200 / 1000 // more than this is a delay
)

func newPlayer(logf func(string, ...any)) *player {
	soundOnce.Do(func() {
		var ready chan struct{}
		soundCtx, ready, soundErr = oto.NewContext(&oto.NewContextOptions{SampleRate: 48000, ChannelCount: 2, Format: oto.FormatFloat32LE, BufferSize: 20 * time.Millisecond})
		if soundErr == nil {
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
			}
		}
	})
	if soundErr != nil {
		logf("app: no sound: %v", soundErr)
		return nil
	}
	s := &player{waiting: true}
	s.p = soundCtx.NewPlayer(s)
	s.p.SetBufferSize(48000 * 8 * 20 / 1000)
	s.p.Play()
	return s
}

func (s *player) push(pcm []float32) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, pcm...)
	if n := len(s.buf); n > soundMost {
		s.buf = append(s.buf[:0], s.buf[(n-soundStart)&^1:]...)
	}
}

// Read gives the sound card samples, or silence.
func (s *player) Read(b []byte) (int, error) {
	n := len(b) / 8 * 2
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting && len(s.buf) >= soundStart {
		s.waiting = false
	}
	have := 0
	if !s.waiting {
		have = min(n, len(s.buf))
		if have < n {
			s.waiting = true
		}
	}
	for i := 0; i < have; i++ {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(s.buf[i]))
	}
	clear(b[4*have : 4*n])
	s.buf = append(s.buf[:0], s.buf[have:]...)
	return 4 * n, nil
}

func (s *player) close() {
	if s != nil {
		s.p.Pause()
		s.p.Close()
	}
}
