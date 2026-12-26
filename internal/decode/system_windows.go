package decode

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

var (
	mfplat          = windows.NewLazySystemDLL("mfplat.dll")
	mfStartup       = mfplat.NewProc("MFStartup")
	mfMediaType     = mfplat.NewProc("MFCreateMediaType")
	mfSample        = mfplat.NewProc("MFCreateSample")
	mfMemory        = mfplat.NewProc("MFCreateMemoryBuffer")
	mfDeviceManager = mfplat.NewProc("MFCreateDXGIDeviceManager")
	d3dCreateDevice = windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice")
	mftEnum         = mfplat.NewProc("MFTEnumEx")
	coFree          = windows.NewLazySystemDLL("ole32.dll").NewProc("CoTaskMemFree")
	coCreate        = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")

	clsidH264Decoder = guid(0x62CE7E72, 0x4C71, 0x4D20, 0xB1, 0x5D, 0x45, 0x28, 0x31, 0xA8, 0x7D, 0x9D)
	iidTransform     = guid(0xBF94C121, 0x5B05, 0x4E6F, 0x80, 0x00, 0xBA, 0x59, 0x89, 0x61, 0x41, 0x4D)
	iid2DBuffer      = guid(0x7DC9D5F9, 0x9ED9, 0x44EC, 0x9B, 0xBF, 0x06, 0x00, 0xBB, 0x58, 0x9F, 0xBB)
	iidMultithread   = guid(0x9B7E4E00, 0x342C, 0x4106, 0xA1, 0x9F, 0x4F, 0x27, 0x04, 0xF6, 0x89, 0xF0)
	iidDXGIBuffer    = guid(0xE7174CFA, 0x1C9E, 0x48B1, 0x88, 0x66, 0x62, 0x62, 0x26, 0xBF, 0xC2, 0x58)
	iidTexture2D     = guid(0x6F15AAF2, 0xD208, 0x4E89, 0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C)
	mtMajorType      = guid(0x48EBA18E, 0xF8C9, 0x4687, 0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F)
	mtSubtype        = guid(0xF7E34C9A, 0x42E8, 0x4714, 0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5)
	mtFrameSize      = guid(0x1652C33D, 0xD6B2, 0x4012, 0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D)
	mtStride         = guid(0x644B4E48, 0x1E02, 0x4516, 0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6)
	mediaVideo       = guid(0x73646976, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	videoH264        = guid(0x34363248, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	videoHEVC        = guid(0x43564548, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	videoAV1         = guid(0x31305641, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	categoryDecoder  = guid(0xD6C02D4B, 0x6833, 0x45B4, 0x97, 0x1A, 0x05, 0xA4, 0xB0, 0x4B, 0xAB, 0x91)
	iidVideoDevice   = guid(0x10EC4D5B, 0x975A, 0x4689, 0xB9, 0xE4, 0xD0, 0xAA, 0xC3, 0x0F, 0xE3, 0x33)
	profileHEVC      = guid(0x5B11D51B, 0x2F4C, 0x4452, 0xBC, 0xC3, 0x09, 0xF2, 0xA1, 0x16, 0x0C, 0xC0)
	profileAV1       = guid(0xB8BE4CCB, 0xCF53, 0x46BA, 0x8D, 0x59, 0xD6, 0xB8, 0xA6, 0xDA, 0x5D, 0x2A)
	videoNV12        = guid(0x3231564E, 0x0000, 0x0010, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71)
	attrLowLatency   = guid(0x9C27891A, 0xED7A, 0x40E1, 0x88, 0xE8, 0xB2, 0x27, 0x27, 0xA0, 0x24, 0xEE)
	attrD3D11Aware   = guid(0x206B4FC8, 0xFCF9, 0x4C51, 0xAF, 0xE3, 0x97, 0x64, 0x36, 0x9E, 0x33, 0xA0)
)

func guid(a uint32, b, c uint16, d ...byte) *windows.GUID {
	return &windows.GUID{Data1: a, Data2: b, Data3: c, Data4: [8]byte(d)}
}

// com is a COM object.
type com uintptr

// call calls a method by its place in the object's table. The addresses in
// args stay valid while it runs.
//
//go:uintptrescapes
func (o com) call(method int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(o.p()))
	fn := *(*uintptr)(ptr(vtbl + uintptr(method)*unsafe.Sizeof(vtbl)))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(o)}, args...)...)
	return r
}

//go:uintptrescapes
func (o com) try(what string, method int, args ...uintptr) error {
	if r := o.call(method, args...); int32(r) < 0 {
		return hresult{what, uint32(r)}
	}
	return nil
}

func (o com) p() unsafe.Pointer { return ptr(uintptr(o)) }

func (o *com) release() {
	if *o != 0 {
		o.call(2)
		*o = 0
	}
}

func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

type hresult struct {
	what string
	code uint32
}

func (h hresult) Error() string { return fmt.Sprintf("%s: %#x", h.what, h.code) }

//go:uintptrescapes
func create(what string, p *windows.LazyProc, args ...uintptr) error {
	if err := p.Find(); err != nil {
		return err
	}
	if r, _, _ := p.Call(args...); int32(r) < 0 {
		return hresult{what, uint32(r)}
	}
	return nil
}

var mfOnce = sync.OnceValue(func() error { return create("MFStartup", mfStartup, 0x20070, 1) })

// mfDecoder is a decoder of Media Foundation. Those for HEVC and AV1 come
// from the Microsoft Store; many computers have them from the start. All
// calls are made on one thread.
type mfDecoder struct {
	tweak string // for a test
	codec string
	o     Options
	name  string
	calls chan func()
	done  chan struct{}

	mft, manager, device com
	hardware             bool
	provides             bool // the decoder brings the memory for pictures
	outSize              uint32
	w, h, stride         int // of the pictures in memory
	sps                  SPS
	pts                  []int64
	out                  int // pictures since the start
	late                 int // frames in a row whose picture did not come at once
}

func newSystem(codec string, o Options) (Decoder, error) {
	if err := mfOnce(); err != nil {
		return nil, err
	}
	d := &mfDecoder{codec: codec, o: o, calls: make(chan func()), done: make(chan struct{})}
	go func() {
		defer close(d.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED) == nil {
			defer windows.CoUninitialize()
		}
		for f := range d.calls {
			f()
		}
	}()
	err := d.on(func() error {
		if codec == "h264" {
			return d.openBest()
		}
		// They want to know the size of the pictures: later. Without the
		// graphics card ffmpeg does it better.
		mft, err := findDecoder(codec)
		mft.release()
		if err == nil && !o.Simple {
			err = d.makeDevice()
			d.device.release()
		}
		return err
	})
	if err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *mfDecoder) openBest() error {
	if !d.o.Simple {
		err := d.open(true)
		if err == nil {
			return nil
		}
		d.o.Logf("decode: not on the graphics card: %v", err)
		d.close()
	}
	return d.open(false)
}

// findDecoder makes the decoder that is installed for a codec.
func findDecoder(codec string) (mft com, err error) {
	if err := mftEnum.Find(); err != nil {
		return 0, err
	}
	type kind struct{ major, sub windows.GUID }
	in := kind{*mediaVideo, *videoHEVC}
	if codec == "av1" {
		in.sub = *videoAV1
	}
	// The category is a structure of 16 bytes: Windows on x64 passes those by
	// address, the others in pieces.
	var args []uintptr
	if runtime.GOARCH == "amd64" {
		args = []uintptr{uintptr(unsafe.Pointer(categoryDecoder))}
	} else {
		args = unsafe.Slice((*uintptr)(unsafe.Pointer(categoryDecoder)), 16/unsafe.Sizeof(uintptr(0)))
	}
	var list uintptr
	var n uint32
	const syncLocalSorted = 0x1 | 0x10 | 0x40
	err = create("MFTEnumEx", mftEnum, append(append([]uintptr{}, args...), syncLocalSorted, uintptr(unsafe.Pointer(&in)), 0, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&n)))...)
	runtime.KeepAlive(categoryDecoder)
	if err != nil || list == 0 {
		return 0, errors.Join(errNoSystem, err)
	}
	defer coFree.Call(list)
	err = errNoSystem
	for _, a := range unsafe.Slice((*com)(ptr(list)), n) {
		if mft == 0 {
			err = a.try("ActivateObject", 33, uintptr(unsafe.Pointer(iidTransform)), uintptr(unsafe.Pointer(&mft)))
		}
		a.release()
	}
	return mft, err
}

// Hardware lists the codecs beyond H.264 that the graphics card decodes, the
// best first.
func Hardware() (list []string) {
	for _, codec := range []string{"av1", "hevc"} {
		d, err := newSystem(codec, Options{Logf: func(string, ...any) {}})
		if err != nil {
			continue
		}
		list = append(list, codec)
		d.Close()
	}
	return list
}

func (d *mfDecoder) on(f func() error) (err error) {
	ok := make(chan struct{})
	d.calls <- func() { err = f(); close(ok) }
	<-ok
	return err
}

func (d *mfDecoder) Name() string {
	if d.hardware {
		return codecName(d.codec) + ", Media Foundation, 显卡解码"
	}
	return codecName(d.codec) + ", Media Foundation"
}

func (d *mfDecoder) open(hardware bool) error {
	d.hardware, d.pts, d.out, d.late = hardware, nil, 0, 0
	if d.codec != "h264" {
		var err error
		if d.mft, err = findDecoder(d.codec); err != nil {
			return err
		}
	} else if err := create("H.264 decoder", coCreate, uintptr(unsafe.Pointer(clsidH264Decoder)), 0, 1, uintptr(unsafe.Pointer(iidTransform)), uintptr(unsafe.Pointer(&d.mft))); err != nil {
		return err
	}
	var attrs com
	if err := d.mft.try("GetAttributes", 8, uintptr(unsafe.Pointer(&attrs))); err != nil {
		return err
	}
	defer attrs.release()
	// A picture goes out as soon as it has come in.
	if err := attrs.try("low latency", 21, uintptr(unsafe.Pointer(attrLowLatency)), 1); err != nil && d.codec == "h264" {
		return err
	}
	d.tweaks()
	if hardware {
		if err := d.openDevice(attrs); err != nil {
			return err
		}
	}
	var in com
	if err := create("MFCreateMediaType", mfMediaType, uintptr(unsafe.Pointer(&in))); err != nil {
		return err
	}
	defer in.release()
	in.call(24, uintptr(unsafe.Pointer(mtMajorType)), uintptr(unsafe.Pointer(mediaVideo)))
	in.call(24, uintptr(unsafe.Pointer(mtSubtype)), uintptr(unsafe.Pointer(map[string]*windows.GUID{"h264": videoH264, "hevc": videoHEVC, "av1": videoAV1}[d.codec])))
	if d.codec != "h264" {
		in.call(22, uintptr(unsafe.Pointer(mtFrameSize)), uintptr(uint64(d.sps.W)<<32|uint64(d.sps.H)))
	}
	if err := d.mft.try("SetInputType", 15, 0, uintptr(in), 0); err != nil {
		return err
	}
	if err := d.outputType(); err != nil {
		return err
	}
	d.mft.call(23, 0x10000000, 0) // begin streaming
	d.mft.call(23, 0x10000003, 0) // start of stream
	return nil
}

// openDevice has the decoder use the graphics card.
func (d *mfDecoder) openDevice(attrs com) error {
	var aware uint32
	if attrs.call(7, uintptr(unsafe.Pointer(attrD3D11Aware)), uintptr(unsafe.Pointer(&aware))); aware == 0 {
		return errors.New("the decoder knows no Direct3D 11")
	}
	if err := d.makeDevice(); err != nil {
		return err
	}
	var mt com
	if d.device.call(0, uintptr(unsafe.Pointer(iidMultithread)), uintptr(unsafe.Pointer(&mt))); mt != 0 {
		mt.call(5, 1) // SetMultithreadProtected
		mt.release()
	}
	var token uint32
	if err := create("MFCreateDXGIDeviceManager", mfDeviceManager, uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&d.manager))); err != nil {
		return err
	}
	if err := d.manager.try("ResetDevice", 7, uintptr(d.device), uintptr(token)); err != nil {
		return err
	}
	return d.mft.try("SET_D3D_MANAGER", 23, 2, uintptr(d.manager))
}

// makeDevice opens the graphics card, if it can decode the codec.
func (d *mfDecoder) makeDevice() error {
	// D3D_DRIVER_TYPE_HARDWARE, with BGRA and video support
	if err := create("D3D11CreateDevice", d3dCreateDevice, 0, 1, 0, 0x20|0x800, 0, 0, 7, uintptr(unsafe.Pointer(&d.device)), 0, 0); err != nil {
		return err
	}
	profile := map[string]*windows.GUID{"hevc": profileHEVC, "av1": profileAV1}[d.codec]
	if profile == nil {
		return nil
	}
	var video com
	if err := d.device.try("ID3D11VideoDevice", 0, uintptr(unsafe.Pointer(iidVideoDevice)), uintptr(unsafe.Pointer(&video))); err != nil {
		return err
	}
	defer video.release()
	var can int32
	const formatNV12 = 103
	if err := video.try("CheckVideoDecoderFormat", 13, uintptr(unsafe.Pointer(profile)), formatNV12, uintptr(unsafe.Pointer(&can))); err != nil {
		return err
	}
	if can == 0 {
		return errors.New("it does not decode " + codecName(d.codec))
	}
	return nil
}

// outputType chooses NV12 and notes how the pictures lie in memory.
func (d *mfDecoder) outputType() error {
	for i := uintptr(0); ; i++ {
		var t com
		if err := d.mft.try("GetOutputAvailableType", 14, 0, i, uintptr(unsafe.Pointer(&t))); err != nil {
			return err
		}
		var sub windows.GUID
		t.call(10, uintptr(unsafe.Pointer(mtSubtype)), uintptr(unsafe.Pointer(&sub)))
		if sub != *videoNV12 {
			t.release()
			continue
		}
		err := d.mft.try("SetOutputType", 16, 0, uintptr(t), 0)
		var size uint64
		t.call(8, uintptr(unsafe.Pointer(mtFrameSize)), uintptr(unsafe.Pointer(&size)))
		var stride uint32
		t.call(7, uintptr(unsafe.Pointer(mtStride)), uintptr(unsafe.Pointer(&stride)))
		t.release()
		if err != nil {
			return err
		}
		d.w, d.h, d.stride = int(size>>32), int(uint32(size)), int(int32(stride))
		if d.stride <= 0 {
			d.stride = d.w
		}
		break
	}
	var info struct{ flags, size, align uint32 }
	if err := d.mft.try("GetOutputStreamInfo", 7, 0, uintptr(unsafe.Pointer(&info))); err != nil {
		return err
	}
	d.provides, d.outSize = info.flags&(0x100|0x200) != 0, info.size
	return nil
}

func (d *mfDecoder) Decode(data []byte, pts int64) error {
	return d.on(func() error {
		s, key := parse(d.codec, data)
		if key {
			d.sps = s
		}
		if d.mft == 0 {
			if !key {
				return errors.New("no keyframe yet")
			}
			if err := d.openBest(); err != nil {
				d.close()
				return err
			}
		}
		if d.codec == "av1" {
			data = withoutDelimiter(data)
		}
		if d.codec == "hevc" && strings.Contains(d.tweak, "aud") {
			data = append(data[:len(data):len(data)], 0, 0, 0, 1, 0x46, 1, 0x50)
		}
		check := d.hardware && key && d.out == 0
		var first *Picture
		if check {
			out := d.o.Out
			d.o.Out = func(p *Picture) { first = p }
			defer func() { d.o.Out = out }()
			defer func() {
				if first != nil {
					out(first)
				}
			}()
		}
		err := d.decode(data, pts)
		if check && err == nil && first != nil {
			err = d.compare(data, first)
		}
		if err != nil && check {
			// It would not even start: do without the graphics card.
			d.o.Logf("decode: the graphics card fails: %v", err)
			d.close()
			if err = d.open(false); err == nil {
				err = d.decode(data, pts)
			}
		}
		if err == nil && d.codec != "h264" {
			if len(d.pts) == 0 {
				d.late = 0
			} else if d.late++; d.late > 5 && !d.o.Simple {
				return ErrLate
			}
		}
		return err
	})
}

// compare checks the first picture of the graphics card against one decoded
// without it: drivers differ in how they lay pictures out in memory.
func (d *mfDecoder) compare(data []byte, got *Picture) error {
	var want *Picture
	s := &mfDecoder{codec: d.codec, o: Options{Out: func(p *Picture) { want = p }}, sps: d.sps}
	err := s.open(false)
	if err == nil {
		err = s.decode(data, 0)
	}
	if err == nil && want == nil {
		s.mft.call(23, 1, 0) // drain
		err = s.collect()
	}
	s.close()
	if err != nil || want == nil {
		return nil // nothing to compare with
	}
	if len(want.Pix) != len(got.Pix) {
		return fmt.Errorf("a picture of %dx%d instead of %dx%d", got.W, got.H, want.W, want.H)
	}
	sum := 0
	for i, v := range want.Pix {
		diff := int(v) - int(got.Pix[i])
		sum += max(diff, -diff)
	}
	if sum > 3*len(want.Pix) {
		return errors.New("the picture is wrong")
	}
	return nil
}

func (d *mfDecoder) decode(data []byte, pts int64) error {
	var buf, sample com
	if err := create("MFCreateMemoryBuffer", mfMemory, uintptr(len(data)), uintptr(unsafe.Pointer(&buf))); err != nil {
		return err
	}
	defer buf.release()
	var p uintptr
	if err := buf.try("Lock", 3, uintptr(unsafe.Pointer(&p)), 0, 0); err != nil {
		return err
	}
	copy(unsafe.Slice((*byte)(ptr(p)), len(data)), data)
	buf.call(4)
	buf.call(6, uintptr(len(data)))
	if err := create("MFCreateSample", mfSample, uintptr(unsafe.Pointer(&sample))); err != nil {
		return err
	}
	defer sample.release()
	if err := sample.try("AddBuffer", 42, uintptr(buf)); err != nil {
		return err
	}
	err := d.mft.try("ProcessInput", 24, 0, uintptr(sample), 0)
	if h, ok := err.(hresult); ok && h.code == 0xC00D36B5 { // not accepting: it is full
		if err := d.collect(); err != nil {
			return err
		}
		err = d.mft.try("ProcessInput", 24, 0, uintptr(sample), 0)
	}
	if err != nil {
		return err
	}
	d.pts = append(d.pts, pts)
	return d.collect()
}

type mfOutput struct {
	stream uint32
	sample com
	status uint32
	events com
}

// collect takes the pictures that are ready.
func (d *mfDecoder) collect() error {
	for {
		out := &mfOutput{}
		if !d.provides {
			var buf com
			if err := create("MFCreateMemoryBuffer", mfMemory, uintptr(d.outSize), uintptr(unsafe.Pointer(&buf))); err != nil {
				return err
			}
			err := create("MFCreateSample", mfSample, uintptr(unsafe.Pointer(&out.sample)))
			if err == nil {
				err = out.sample.try("AddBuffer", 42, uintptr(buf))
			}
			buf.release()
			if err != nil {
				out.sample.release()
				return err
			}
		}
		var status uint32
		err := d.mft.try("ProcessOutput", 25, 0, 1, uintptr(unsafe.Pointer(out)), uintptr(unsafe.Pointer(&status)))
		out.events.release()
		if h, ok := err.(hresult); ok {
			out.sample.release()
			switch h.code {
			case 0xC00D6D72: // needs more input
				return nil
			case 0xC00D6D61: // the size has changed
				if err := d.outputType(); err != nil {
					return err
				}
				continue
			}
			return err
		}
		if out.sample == 0 {
			return nil
		}
		err = d.deliver(out.sample)
		out.sample.release()
		if err != nil {
			return err
		}
	}
}

func (d *mfDecoder) deliver(sample com) error {
	var buf, two com
	if err := sample.try("GetBufferByIndex", 40, 0, uintptr(unsafe.Pointer(&buf))); err != nil {
		return err
	}
	defer buf.release()
	stride, rows, base := d.stride, d.h, uintptr(0)
	if buf.call(0, uintptr(unsafe.Pointer(iid2DBuffer)), uintptr(unsafe.Pointer(&two))); two != 0 {
		defer two.release()
		var pitch int32
		if err := two.try("Lock2D", 3, uintptr(unsafe.Pointer(&base)), uintptr(unsafe.Pointer(&pitch))); err != nil {
			return err
		}
		defer two.call(4)
		stride = int(pitch)
		if h := textureHeight(buf); h > 0 {
			rows = h
		}
	} else {
		if err := buf.try("Lock", 3, uintptr(unsafe.Pointer(&base)), 0, 0); err != nil {
			return err
		}
		defer buf.call(4)
	}
	if d.w <= 0 || d.h <= 0 || stride < d.w || rows < d.h || base == 0 {
		return fmt.Errorf("strange picture: %dx%d, %d a row", d.w, d.h, stride)
	}
	w, h := d.w, d.h
	if d.sps.W > 0 && d.sps.W <= w && d.sps.H <= h {
		w, h = d.sps.W, d.sps.H
	}
	mem := unsafe.Slice((*byte)(ptr(base)), stride*(rows+rows/2))
	p := NewPicture(w, h)
	p.Full, p.BT601 = d.sps.Full, d.sps.BT601
	if len(d.pts) > 0 {
		p.PTS, d.pts = d.pts[0], d.pts[1:]
	}
	cx, cy := d.sps.CropX&^1, d.sps.CropY&^1
	p.copyNV12(mem[cy*stride+cx:], mem[rows*stride+cy/2*stride+cx:], stride, stride)
	d.out++
	d.o.Out(p)
	return nil
}

// textureHeight is how many rows a picture on the graphics card really has;
// 0 if it is not there.
func textureHeight(buf com) int {
	var dx, tex com
	buf.call(0, uintptr(unsafe.Pointer(iidDXGIBuffer)), uintptr(unsafe.Pointer(&dx)))
	if dx == 0 {
		return 0
	}
	defer dx.release()
	dx.call(3, uintptr(unsafe.Pointer(iidTexture2D)), uintptr(unsafe.Pointer(&tex)))
	if tex == 0 {
		return 0
	}
	defer tex.release()
	var desc [11]uint32
	tex.call(10, uintptr(unsafe.Pointer(&desc)))
	return int(desc[1])
}

func (d *mfDecoder) close() {
	d.mft.release()
	d.manager.release()
	d.device.release()
}

func (d *mfDecoder) Close() {
	d.on(func() error { d.close(); return nil })
	close(d.calls)
	<-d.done
}

type variant struct {
	vt      uint16
	_       [3]uint16
	val, _2 uint64
}

func (d *mfDecoder) tweaks() {
	if d.tweak == "" {
		return
	}
	var api com
	if err := d.mft.try("ICodecAPI", 0, uintptr(unsafe.Pointer(guid(0x901DB4C7, 0x31CE, 0x41A2, 0x85, 0xDC, 0x8F, 0xA0, 0xBF, 0x41, 0xB8, 0xDA))), uintptr(unsafe.Pointer(&api))); err != nil {
		d.o.Logf("%v", err)
		return
	}
	defer api.release()
	set := func(name string, id *windows.GUID, vt uint16, v uint64) {
		if strings.Contains(d.tweak, name) {
			x := &variant{vt: vt, val: v}
			d.o.Logf("%s: supported %#x, set %v", name, api.call(3, uintptr(unsafe.Pointer(id))), api.try("SetValue", 9, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(x))))
		}
	}
	set("lowint", attrLowLatency, 19, 1)
	set("lowbool", attrLowLatency, 11, 0xffff)
	set("threads", guid(0x9561C3E8, 0xEA9E, 0x4435, 0x9B, 0x1E, 0xA9, 0x3E, 0x69, 0x18, 0x94, 0xD8), 19, 1)
}
