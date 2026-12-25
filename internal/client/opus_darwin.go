package client

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// WebKit can only decode Opus since macOS 26. For the older ones the sound is
// decoded here, by the system's AudioToolbox, and the page gets samples.

// audioFormat is an AudioStreamBasicDescription.
type audioFormat struct {
	Rate                                                       float64
	ID, Flags, PacketBytes, PacketFrames, FrameBytes, Channels uint32
	Bits, _                                                    uint32
}

type audioBufferList struct {
	N, _           uint32
	Channels, Size uint32
	Data           unsafe.Pointer
}

type packetDescription struct {
	Start        int64
	Frames, Size uint32
}

var (
	atOnce    sync.Once
	atErr     error
	atNew     func(in, out *audioFormat, conv *uintptr) int32
	atFill    func(conv, proc, user uintptr, frames *uint32, out *audioBufferList, desc uintptr) int32
	atDispose func(conv uintptr) int32
	atInput   uintptr
	atMu      sync.Mutex
	atOpen    = map[uintptr]*opusDecoder{} // by converter
)

func loadAudioToolbox() error {
	atOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				atErr = fmt.Errorf("AudioToolbox: %v", r)
			}
		}()
		lib, err := purego.Dlopen("/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			atErr = err
			return
		}
		purego.RegisterLibFunc(&atNew, lib, "AudioConverterNew")
		purego.RegisterLibFunc(&atFill, lib, "AudioConverterFillComplexBuffer")
		purego.RegisterLibFunc(&atDispose, lib, "AudioConverterDispose")
		atInput = purego.NewCallback(func(conv uintptr, packets *uint32, list *audioBufferList, desc **packetDescription, _ uintptr) uintptr {
			atMu.Lock()
			d := atOpen[conv]
			atMu.Unlock()
			if d == nil || d.next == nil {
				*packets = 0
				return noMoreInput
			}
			d.current, d.next = d.next, nil // the converter reads it after we return
			d.desc = packetDescription{Size: uint32(len(d.current))}
			*packets = 1
			list.N, list.Channels, list.Size, list.Data = 1, 2, uint32(len(d.current)), unsafe.Pointer(&d.current[0])
			if desc != nil {
				*desc = &d.desc
			}
			return 0
		})
	})
	return atErr
}

// noMoreInput is our own code: with 0 the converter would take it for the end
// of the stream.
const noMoreInput = 0x6d6f7265 // 'more'

// opusDecoder turns the host's sound (48 kHz stereo, 10 ms a packet) into
// interleaved 32-bit float samples.
type opusDecoder struct {
	conv          uintptr
	next, current []byte
	desc          packetDescription
}

func newOpusDecoder() (*opusDecoder, error) {
	if err := loadAudioToolbox(); err != nil {
		return nil, err
	}
	const (
		opus        = 0x6f707573 // 'opus'
		linearPCM   = 0x6c70636d // 'lpcm'
		floatPacked = 1 | 8
	)
	in := &audioFormat{Rate: 48000, ID: opus, PacketFrames: 480, Channels: 2}
	out := &audioFormat{Rate: 48000, ID: linearPCM, Flags: floatPacked, PacketBytes: 8, PacketFrames: 1, FrameBytes: 8, Channels: 2, Bits: 32}
	d := &opusDecoder{}
	if r := atNew(in, out, &d.conv); r != 0 {
		return nil, fmt.Errorf("AudioConverterNew: error %d", r)
	}
	atMu.Lock()
	atOpen[d.conv] = d
	atMu.Unlock()
	return d, nil
}

func (d *opusDecoder) decode(packet []byte) ([]byte, error) {
	if len(packet) == 0 {
		return nil, errors.New("empty packet")
	}
	const maxFrames = 5760 // 120 ms, the longest packet there is
	d.next = packet
	buf := make([]byte, maxFrames*8)
	frames := uint32(maxFrames)
	out := &audioBufferList{N: 1, Channels: 2, Size: uint32(len(buf)), Data: unsafe.Pointer(&buf[0])}
	r := atFill(d.conv, atInput, 0, &frames, out, 0)
	if r != 0 && r != noMoreInput {
		return nil, fmt.Errorf("AudioConverter: error %d", r)
	}
	return buf[:frames*8], nil
}

func (d *opusDecoder) close() {
	atMu.Lock()
	delete(atOpen, d.conv)
	atMu.Unlock()
	atDispose(d.conv)
}
