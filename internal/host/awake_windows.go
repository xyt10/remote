//go:build windows

package host

import (
	"runtime"
	"sync"
	"time"
	"unsafe"
)

var (
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	procGetSystemPowerStatus    = kernel32.NewProc("GetSystemPowerStatus")
)

const (
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
	esContinuous      = 0x80000000
)

// holdState keeps an execution state request alive: it belongs to the
// thread that made it, so one thread is parked for as long as it is needed.
// want is asked again from time to time.
func holdState(want func() uintptr) (release func()) {
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with us, and its request with it
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			procSetThreadExecutionState.Call(esContinuous | want())
			select {
			case <-done:
				procSetThreadExecutionState.Call(esContinuous)
				return
			case <-t.C:
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// keepScreenOn switches the screen on and keeps it on while streaming.
func keepScreenOn() func() {
	// Only input wakes a screen that is already off; a mouse move by
	// nothing is enough.
	in := mouseINPUT{typ: inputMouse, mi: mouseInput{flags: mouseMove}}
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return holdState(func() uintptr { return esSystemRequired | esDisplayRequired })
}

// keepReachable stops the computer from sleeping while on mains power.
func keepReachable() func() {
	return holdState(func() uintptr {
		if onBattery() {
			return 0
		}
		return esSystemRequired
	})
}

func onBattery() bool {
	var s struct {
		ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
		BatteryLifeTime, BatteryFullLifeTime                            uint32
	}
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s)))
	return r != 0 && s.ACLineStatus == 0
}
