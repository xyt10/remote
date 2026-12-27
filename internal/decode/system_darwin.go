package decode

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

func hide(*exec.Cmd) {}

var (
	vtOnce sync.Once
	vtErr  error

	cmFormatFromHEVC func(alloc uintptr, n uintptr, sets *unsafe.Pointer, sizes *uintptr, nalLen int32, extensions uintptr, out *uintptr) int32
	vtHardware       func(codec uint32) bool
	cmFormatFromH264 func(alloc uintptr, n uintptr, sets *unsafe.Pointer, sizes *uintptr, nalLen int32, out *uintptr) int32
	cmBlockBuffer    func(alloc uintptr, mem unsafe.Pointer, size uintptr, memAlloc uintptr, src unsafe.Pointer, off, n uintptr, flags uint32, out *uintptr) int32
	cmBlockReplace   func(src unsafe.Pointer, buf uintptr, off, n uintptr) int32
	cmSampleReady    func(alloc, data, format uintptr, samples, timings uintptr, timing unsafe.Pointer, sizesN uintptr, sizes *uintptr, out *uintptr) int32
	vtCreate         func(alloc, format, spec, attrs uintptr, callback *vtCallback, out *uintptr) int32
	vtDecode         func(session, sample uintptr, flags uint32, frame uintptr, info *uint32) int32
	vtWait           func(session uintptr) int32
	vtInvalidate     func(session uintptr)
	vtSetProperty    func(session, key, value uintptr) int32
	cvLock           func(buf uintptr, flags uint64) int32
	cvUnlock         func(buf uintptr, flags uint64) int32
	cvPlane          func(buf uintptr, plane uintptr) unsafe.Pointer
	cvStride         func(buf uintptr, plane uintptr) uintptr
	cvWidth          func(buf uintptr) uintptr
	cvHeight         func(buf uintptr) uintptr
	cfRelease        func(uintptr)
	cfNumber         func(alloc uintptr, typ int, v unsafe.Pointer) uintptr
	cfDictionary     func(alloc uintptr, keys, values *uintptr, n int, kc, vc uintptr) uintptr

	cfTrue, cfKeyCB, cfValueCB, cvPixelFormat, vtRealTime uintptr
	vtOutput                                              uintptr

	vtMu   sync.Mutex
	vtNext uintptr
	vtOpen = map[uintptr]*vtDecoder{}
)

type vtCallback struct{ fn, user uintptr }

func loadVT() error {
	vtOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				vtErr = fmt.Errorf("VideoToolbox: %v", r)
			}
		}()
		open := func(name string) uintptr {
			h, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err != nil {
				panic(err)
			}
			return h
		}
		value := func(lib uintptr, name string) uintptr {
			p, err := purego.Dlsym(lib, name)
			if err != nil {
				panic(err)
			}
			return **(**uintptr)(unsafe.Pointer(&p))
		}
		cf, cm, cv, vt := open("CoreFoundation"), open("CoreMedia"), open("CoreVideo"), open("VideoToolbox")
		for name, f := range map[string]any{
			"CMVideoFormatDescriptionCreateFromH264ParameterSets": &cmFormatFromH264,
			"CMVideoFormatDescriptionCreateFromHEVCParameterSets": &cmFormatFromHEVC,
			"CMBlockBufferCreateWithMemoryBlock":                  &cmBlockBuffer,
			"CMBlockBufferReplaceDataBytes":                       &cmBlockReplace,
			"CMSampleBufferCreateReady":                           &cmSampleReady,
		} {
			purego.RegisterLibFunc(f, cm, name)
		}
		for name, f := range map[string]any{
			"VTDecompressionSessionCreate":                    &vtCreate,
			"VTDecompressionSessionDecodeFrame":               &vtDecode,
			"VTDecompressionSessionWaitForAsynchronousFrames": &vtWait,
			"VTDecompressionSessionInvalidate":                &vtInvalidate,
			"VTIsHardwareDecodeSupported":                     &vtHardware,
			"VTSessionSetProperty":                            &vtSetProperty,
		} {
			purego.RegisterLibFunc(f, vt, name)
		}
		for name, f := range map[string]any{
			"CVPixelBufferLockBaseAddress":       &cvLock,
			"CVPixelBufferUnlockBaseAddress":     &cvUnlock,
			"CVPixelBufferGetBaseAddressOfPlane": &cvPlane,
			"CVPixelBufferGetBytesPerRowOfPlane": &cvStride,
			"CVPixelBufferGetWidth":              &cvWidth,
			"CVPixelBufferGetHeight":             &cvHeight,
		} {
			purego.RegisterLibFunc(f, cv, name)
		}
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&cfNumber, cf, "CFNumberCreate")
		purego.RegisterLibFunc(&cfDictionary, cf, "CFDictionaryCreate")
		cfTrue = value(cf, "kCFBooleanTrue")
		cfKeyCB, _ = purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks")
		cfValueCB, _ = purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks")
		cvPixelFormat = value(cv, "kCVPixelBufferPixelFormatTypeKey")
		vtRealTime = value(vt, "kVTDecompressionPropertyKey_RealTime")
		// The times that follow are passed on the stack.
		vtOutput = purego.NewCallback(func(user, frame uintptr, status int32, info uint32, image uintptr) {
			vtMu.Lock()
			d := vtOpen[user]
			vtMu.Unlock()
			if d != nil {
				d.output(status, image)
			}
		})
	})
	return vtErr
}

// vtDecoder decodes with VideoToolbox. Decode returns when the picture has
// been delivered.
type vtDecoder struct {
	codec   string
	o       Options
	id      uintptr
	sets    []byte // the parameter sets in use
	sps     SPS
	format  uintptr
	session uintptr
	pts     int64
	err     error
}

// Hardware lists the codecs beyond H.264 that the graphics card decodes, the
// best first.
func Hardware() []string {
	if loadVT() == nil && vtHardware('h'<<24|'v'<<16|'c'<<8|'1') {
		return []string{"hevc"}
	}
	return nil
}

func newSystem(codec string, o Options) (Decoder, error) {
	if codec == "av1" {
		return nil, errNoSystem // only the newest Macs have one
	}
	if err := loadVT(); err != nil {
		return nil, err
	}
	d := &vtDecoder{codec: codec, o: o}
	vtMu.Lock()
	vtNext++
	d.id = vtNext
	vtOpen[d.id] = d
	vtMu.Unlock()
	return d, nil
}

func (d *vtDecoder) Name() string { return codecName(d.codec) + ", VideoToolbox" }

func (d *vtDecoder) output(status int32, image uintptr) {
	if status != 0 || image == 0 {
		d.err = fmt.Errorf("VideoToolbox: frame: %d", status)
		return
	}
	if r := cvLock(image, 1); r != 0 {
		d.err = fmt.Errorf("VideoToolbox: lock: %d", r)
		return
	}
	defer cvUnlock(image, 1)
	w, h := int(cvWidth(image)), int(cvHeight(image))
	ys, cs := int(cvStride(image, 0)), int(cvStride(image, 1))
	yp, cp := cvPlane(image, 0), cvPlane(image, 1)
	if yp == nil || cp == nil || w <= 0 || h <= 0 {
		d.err = errors.New("VideoToolbox: no planes")
		return
	}
	p := NewPicture(w, h)
	p.PTS, p.Full, p.BT601 = d.pts, d.sps.Full, d.sps.BT601
	ch := (h + 1) / 2
	p.copyNV12(padded(unsafe.Slice((*byte)(yp), ys*h), ys, h, p.H), unsafe.Slice((*byte)(cp), cs*ch), ys, cs)
	d.o.Out(p)
}

// padded repeats the last row if the picture has an odd number of them.
func padded(b []byte, stride, h, want int) []byte {
	if h == want {
		return b
	}
	return append(b[:len(b):len(b)], b[(h-1)*stride:]...)
}

func (d *vtDecoder) Decode(data []byte, pts int64) error {
	var sets [][]byte
	body := make([]byte, 0, len(data)+16)
	nals(data, func(n []byte) {
		if len(n) == 0 {
			return
		}
		t := n[0] & 0x1f
		if d.codec == "hevc" {
			t = n[0] >> 1 & 0x3f
			t = map[byte]byte{32: 7, 33: 7, 34: 7, 35: 9}[t]
		}
		switch t {
		case 7, 8: // parameter sets
			sets = append(sets, n)
		case 9: // delimiter
		default:
			body = binary.BigEndian.AppendUint32(body, uint32(len(n)))
			body = append(body, n...)
		}
	})
	if len(sets) >= 2 {
		if all := bytes.Join(sets, []byte{0, 0, 1}); d.session == 0 || !bytes.Equal(all, d.sets) {
			d.end()
			d.sps, _ = parse(d.codec, data)
			if err := d.begin(sets); err != nil {
				return err
			}
			d.sets = all
		}
	}
	if d.session == 0 {
		return errors.New("no keyframe yet")
	}
	if len(body) == 0 {
		return nil
	}
	size := uintptr(len(body))
	var block, sample uintptr
	// The buffer has memory of its own: the decoder may keep it.
	if r := cmBlockBuffer(0, nil, size, 0, nil, 0, size, 1, &block); r != 0 {
		return fmt.Errorf("CMBlockBufferCreate: %d", r)
	}
	defer cfRelease(block)
	r := cmBlockReplace(unsafe.Pointer(&body[0]), block, 0, size)
	runtime.KeepAlive(body)
	if r != 0 {
		return fmt.Errorf("CMBlockBufferReplaceDataBytes: %d", r)
	}
	if r := cmSampleReady(0, block, d.format, 1, 0, nil, 1, &size, &sample); r != 0 {
		return fmt.Errorf("CMSampleBufferCreateReady: %d", r)
	}
	defer cfRelease(sample)
	d.pts, d.err = pts, nil
	if r := vtDecode(d.session, sample, 0, 0, nil); r != 0 {
		return fmt.Errorf("VTDecompressionSessionDecodeFrame: %d", r)
	}
	return d.err
}

func (d *vtDecoder) begin(sets [][]byte) error {
	var pin runtime.Pinner
	defer pin.Unpin()
	ptrs, sizes := make([]unsafe.Pointer, len(sets)), make([]uintptr, len(sets))
	for i, s := range sets {
		pin.Pin(&s[0])
		ptrs[i], sizes[i] = unsafe.Pointer(&s[0]), uintptr(len(s))
	}
	var r int32
	if d.codec == "hevc" {
		r = cmFormatFromHEVC(0, uintptr(len(sets)), &ptrs[0], &sizes[0], 4, 0, &d.format)
	} else {
		r = cmFormatFromH264(0, uintptr(len(sets)), &ptrs[0], &sizes[0], 4, &d.format)
	}
	if r != 0 {
		return fmt.Errorf("CMVideoFormatDescriptionCreate: %d", r)
	}
	kind := int32('4'<<24 | '2'<<16 | '0'<<8 | 'v')
	if d.sps.Full {
		kind = '4'<<24 | '2'<<16 | '0'<<8 | 'f'
	}
	n := cfNumber(0, 3, unsafe.Pointer(&kind)) // kCFNumberSInt32Type
	defer cfRelease(n)
	attrs := cfDictionary(0, &cvPixelFormat, &n, 1, cfKeyCB, cfValueCB)
	defer cfRelease(attrs)
	cb := vtCallback{vtOutput, d.id}
	if r := vtCreate(0, d.format, 0, attrs, &cb, &d.session); r != 0 {
		d.end()
		return fmt.Errorf("VTDecompressionSessionCreate: %d", r)
	}
	vtSetProperty(d.session, vtRealTime, cfTrue)
	return nil
}

func (d *vtDecoder) end() {
	if d.session != 0 {
		vtWait(d.session)
		vtInvalidate(d.session)
		cfRelease(d.session)
		d.session = 0
	}
	if d.format != 0 {
		cfRelease(d.format)
		d.format = 0
	}
	d.sets = nil
}

func (d *vtDecoder) Close() {
	d.end()
	vtMu.Lock()
	delete(vtOpen, d.id)
	vtMu.Unlock()
}
