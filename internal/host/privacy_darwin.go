//go:build darwin

package host

import (
	"errors"
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

// Privacy: the monitors get a colour table in which everything is black.
// Screen capture takes the picture before that. An event tap drops what the
// Mac's own mouse and keyboard do; events that a program posted, such as
// ours, name its process and pass.

func canPrivacy() bool { return loadCG() == nil }

var privacyAPI struct {
	once sync.Once
	err  error

	setTable    func(id uint32, n uint32, r, g, b *float32) int32
	restore     func()
	tapCreate   func(tap, place, options uint32, mask uint64, cb, info uintptr) uintptr
	tapEnable   func(port uintptr, on bool)
	getField    func(ev uintptr, field uint32) int64
	portSource  func(alloc, port uintptr, order int64) uintptr
	currentLoop func() uintptr
	addSource   func(loop, src, mode uintptr)
	runLoop     func()
	stopLoop    func(loop uintptr)
	invalidate  func(port uintptr)
	commonModes uintptr
	callback    uintptr
	port        uintptr
}

func loadPrivacy() error {
	p := &privacyAPI
	p.once.Do(func() {
		if p.err = loadCG(); p.err != nil {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				p.err = errors.New("CoreGraphics is not as expected")
			}
		}()
		const rtld = purego.RTLD_NOW | purego.RTLD_GLOBAL
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", rtld)
		if err != nil {
			p.err = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", rtld)
		if err != nil {
			p.err = err
			return
		}
		purego.RegisterLibFunc(&p.setTable, cg, "CGSetDisplayTransferByTable")
		purego.RegisterLibFunc(&p.restore, cg, "CGDisplayRestoreColorSyncSettings")
		purego.RegisterLibFunc(&p.tapCreate, cg, "CGEventTapCreate")
		purego.RegisterLibFunc(&p.tapEnable, cg, "CGEventTapEnable")
		purego.RegisterLibFunc(&p.getField, cg, "CGEventGetIntegerValueField")
		purego.RegisterLibFunc(&p.portSource, cf, "CFMachPortCreateRunLoopSource")
		purego.RegisterLibFunc(&p.invalidate, cf, "CFMachPortInvalidate")
		purego.RegisterLibFunc(&p.currentLoop, cf, "CFRunLoopGetCurrent")
		purego.RegisterLibFunc(&p.addSource, cf, "CFRunLoopAddSource")
		purego.RegisterLibFunc(&p.runLoop, cf, "CFRunLoopRun")
		purego.RegisterLibFunc(&p.stopLoop, cf, "CFRunLoopStop")
		sym, err := purego.Dlsym(cf, "kCFRunLoopCommonModes")
		if err != nil {
			p.err = err
			return
		}
		p.commonModes = **(**uintptr)(ptrTo(&sym))
		p.callback = purego.NewCallback(func(_ uintptr, typ uint32, ev, _ uintptr) uintptr {
			const byTimeout, byUser, sourcePID = 0xfffffffe, 0xffffffff, 41
			if typ == byTimeout || typ == byUser {
				p.tapEnable(p.port, true)
				return ev
			}
			if p.getField(ev, sourcePID) == 0 {
				return 0
			}
			return ev
		})
	})
	return p.err
}

func startPrivacy(logf func(string, ...any)) (end func(), err error) {
	if err := loadPrivacy(); err != nil {
		return nil, err
	}
	p := &privacyAPI
	black := func() error {
		var ids [16]uint32
		var n uint32
		if cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n) != 0 || n == 0 {
			return errors.New("no monitor")
		}
		table := [2]float32{}
		for _, id := range ids[:n] {
			if p.setTable(id, 2, &table[0], &table[0], &table[0]) != 0 {
				return errors.New("this monitor cannot be blacked out")
			}
		}
		return nil
	}
	if err := black(); err != nil {
		p.restore()
		return nil, err
	}
	stop, stopped, loop := make(chan struct{}), make(chan struct{}), make(chan uintptr, 1)
	go func() {
		defer close(stopped)
		// Night Shift, a new monitor and others set tables of their own.
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				black()
			}
		}
	}()
	tapEnded := make(chan struct{})
	go func() {
		defer close(tapEnded)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		// Keys, buttons, movements, the wheel and media keys.
		const mask = 0xe405cfe
		if p.port = p.tapCreate(0, 0, 0, mask, p.callback, 0); p.port == 0 {
			logf("host: this Mac's own keyboard and mouse stay on: no permission")
			loop <- 0
			return
		}
		src := p.portSource(0, p.port, 0)
		l := p.currentLoop()
		p.addSource(l, src, p.commonModes)
		loop <- l
		p.runLoop()
		p.invalidate(p.port)
		cfRelease(src)
		cfRelease(p.port)
	}()
	l := <-loop
	return func() {
		close(stop)
		if l != 0 {
			for ended := false; !ended; { // it may not run yet
				p.stopLoop(l)
				select {
				case <-tapEnded:
					ended = true
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
		<-stopped
		p.restore()
	}, nil
}
