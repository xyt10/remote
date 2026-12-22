//go:build windows

package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
)

// platformAudio captures whatever the default playback device plays with
// WASAPI loopback (what Sunshine does), and pipes the raw samples into
// ffmpeg for Opus encoding. No "Stereo Mix" or virtual cable needed.
func platformAudio(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
	return &audioInput{open: func(ctx context.Context) (io.ReadCloser, []string, error) {
		return startLoopback(ctx, logf)
	}}, nil
}

var errDeviceChanged = errors.New("the playback device was changed")

type pcmFormat struct {
	rate, channels int
	sample         string // ffmpeg raw format: f32le, s16le, s32le
}

func startLoopback(ctx context.Context, logf func(string, ...any)) (io.ReadCloser, []string, error) {
	pr, pw := io.Pipe()
	ready := make(chan error, 1)
	var format pcmFormat
	go func() {
		err := loopback(ctx, pw, &format, ready)
		pw.CloseWithError(err)
	}()
	if err := <-ready; err != nil {
		return nil, nil, fmt.Errorf("WASAPI loopback: %w", err)
	}
	logf("host: capturing system audio (WASAPI loopback, %d Hz, %d ch, %s)", format.rate, format.channels, format.sample)
	args := []string{"-f", format.sample, "-ar", strconv.Itoa(format.rate), "-ac", strconv.Itoa(format.channels), "-i", "pipe:0"}
	return pr, args, nil
}

func loopback(ctx context.Context, w io.Writer, format *pcmFormat, ready chan<- error) (err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	started := false
	defer func() {
		if !started {
			ready <- err
		}
	}()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE: already initialised
			return err
		}
	}
	defer ole.CoUninitialize()

	var enum *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &enum); err != nil {
		return err
	}
	defer enum.Release()
	var dev *wca.IMMDevice
	if err := enum.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &dev); err != nil {
		return fmt.Errorf("no default playback device: %w", err)
	}
	defer dev.Release()
	endpoint := func(d *wca.IMMDevice) (id string) {
		d.GetId(&id)
		return id
	}
	current := endpoint(dev)
	var ac *wca.IAudioClient
	if err := dev.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return err
	}
	defer ac.Release()
	var wfx *wca.WAVEFORMATEX
	if err := ac.GetMixFormat(&wfx); err != nil {
		return err
	}
	defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(wfx)))

	format.rate, format.channels = int(wfx.NSamplesPerSec), int(wfx.NChannels)
	isFloat := wfx.WFormatTag == 3 // WAVE_FORMAT_IEEE_FLOAT
	if wfx.WFormatTag == 0xFFFE && wfx.CbSize >= 22 {
		// WAVEFORMATEXTENSIBLE: the SubFormat GUID starts at byte 24; its
		// first field is 3 for IEEE float, 1 for PCM.
		raw := unsafe.Slice((*byte)(unsafe.Pointer(wfx)), 40)
		isFloat = binary.LittleEndian.Uint32(raw[24:]) == 3
	}
	switch {
	case isFloat && wfx.WBitsPerSample == 32:
		format.sample = "f32le"
	case wfx.WBitsPerSample == 16:
		format.sample = "s16le"
	case wfx.WBitsPerSample == 32:
		format.sample = "s32le"
	default:
		return fmt.Errorf("unsupported mix format (%d bits)", wfx.WBitsPerSample)
	}
	block := int(wfx.NBlockAlign)

	const bufferDuration = 20 * 10000 // 20 ms in 100 ns units
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_LOOPBACK, bufferDuration, 0, wfx, nil); err != nil {
		return err
	}
	var cc *wca.IAudioCaptureClient
	if err := ac.GetService(wca.IID_IAudioCaptureClient, &cc); err != nil {
		return err
	}
	defer cc.Release()
	if err := ac.Start(); err != nil {
		return err
	}
	defer ac.Stop()
	started = true
	ready <- nil

	// Loopback streams produce nothing while nothing plays. Feed silence
	// then, so the encoder keeps a steady clock and the client's buffer
	// does not drain into a long gap.
	silence := make([]byte, format.rate/100*block) // 10 ms
	lastData, lastCheck := time.Now(), time.Now()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if time.Since(lastCheck) > time.Second {
			// Another device was chosen, or headphones plugged in: the
			// capture starts again on that one.
			lastCheck = time.Now()
			var now *wca.IMMDevice
			if enum.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &now) == nil {
				id := endpoint(now)
				now.Release()
				if id != current {
					return errDeviceChanged
				}
			}
		}
		got := false
		for {
			var frames uint32
			if err := cc.GetNextPacketSize(&frames); err != nil {
				return fmt.Errorf("device changed or lost: %w", err)
			}
			if frames == 0 {
				break
			}
			var data *byte
			var flags uint32
			var devPos, qpcPos uint64
			if err := cc.GetBuffer(&data, &frames, &flags, &devPos, &qpcPos); err != nil {
				return err
			}
			n := int(frames) * block
			var chunk []byte
			if flags&wca.AUDCLNT_BUFFERFLAGS_SILENT != 0 || data == nil {
				chunk = make([]byte, n)
			} else {
				chunk = append([]byte(nil), unsafe.Slice(data, n)...)
			}
			cc.ReleaseBuffer(frames)
			if _, err := w.Write(chunk); err != nil {
				return err
			}
			got = true
		}
		if got {
			lastData = time.Now()
		} else if time.Since(lastData) >= 10*time.Millisecond {
			if _, err := w.Write(silence); err != nil {
				return err
			}
			lastData = lastData.Add(10 * time.Millisecond)
		}
	}
}
