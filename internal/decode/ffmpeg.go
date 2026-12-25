package decode

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ffmpegDecoder has ffmpeg decode. It is started when the size of the
// pictures is known, and again when it changes.
type ffmpegDecoder struct {
	o    Options
	sps  SPS
	in   io.WriteCloser
	cmd  *exec.Cmd
	done chan struct{}
	errs bytes.Buffer

	mu  sync.Mutex
	pts []int64
}

func newFFmpeg(o Options) (Decoder, error) {
	if _, err := exec.LookPath(o.FFmpeg); err != nil {
		return nil, err
	}
	return &ffmpegDecoder{o: o}, nil
}

func (d *ffmpegDecoder) Name() string { return "H.264, ffmpeg" }

func (d *ffmpegDecoder) Decode(data []byte, pts int64) error {
	if s, ok := ParseSPS(data); ok && (d.cmd == nil || s != d.sps) {
		d.stop()
		d.sps = s
		if err := d.start(); err != nil {
			return err
		}
	}
	if d.cmd == nil {
		return errors.New("no keyframe yet")
	}
	d.mu.Lock()
	d.pts = append(d.pts, pts)
	d.mu.Unlock()
	// The delimiter tells the parser that the frame is complete; else it
	// would wait for the next one.
	_, err := d.in.Write(append(data[:len(data):len(data)], 0, 0, 0, 1, 9, 0xf0))
	if err != nil {
		<-d.done
		return errors.New("ffmpeg: " + strings.TrimSpace(d.errs.String()))
	}
	return nil
}

func (d *ffmpegDecoder) start() error {
	// With more than one thread for its output, it would keep pictures until
	// the next ones come.
	cmd := exec.Command(d.o.FFmpeg, "-hide_banner", "-loglevel", "error", "-probesize", "32", "-analyzeduration", "0",
		"-flags", "low_delay", "-thread_type", "slice", "-f", "h264", "-i", "pipe:0",
		"-threads", "1", "-fps_mode", "passthrough", "-flush_packets", "1", "-f", "rawvideo", "-pix_fmt", "nv12", "pipe:1")
	hide(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	d.errs.Reset()
	cmd.Stderr = &d.errs
	if err := cmd.Start(); err != nil {
		return err
	}
	d.cmd, d.in, d.done, d.pts = cmd, in, make(chan struct{}), nil
	go func(s SPS, done chan struct{}) {
		defer close(done)
		defer cmd.Wait()
		w, h := s.W, s.H
		buf := make([]byte, w*h+2*((w+1)/2)*((h+1)/2))
		for {
			if _, err := io.ReadFull(out, buf); err != nil {
				return
			}
			p := NewPicture(w, h)
			p.copyNV12(buf, buf[w*h:], w, (w+1)&^1)
			p.Full, p.BT601 = s.Full, s.BT601
			d.mu.Lock()
			if len(d.pts) > 0 {
				p.PTS, d.pts = d.pts[0], d.pts[1:]
			}
			d.mu.Unlock()
			d.o.Out(p)
		}
	}(d.sps, d.done)
	return nil
}

func (d *ffmpegDecoder) stop() {
	if d.cmd == nil {
		return
	}
	d.in.Close()
	select {
	case <-d.done:
	case <-time.After(time.Second):
		d.cmd.Process.Kill()
		<-d.done
	}
	d.cmd = nil
}

func (d *ffmpegDecoder) Close() { d.stop() }
