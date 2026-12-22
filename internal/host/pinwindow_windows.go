//go:build windows

package host

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWTSSendMessage = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSSendMessageW")

// showPIN opens a message box in our session and returns when it is closed
// or the PIN has expired. Windows itself shows it, so it also works for the
// service and on top of a full screen program.
func showPIN(name, pin string) {
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) != nil {
		return
	}
	title, _ := windows.UTF16FromString(pinTitle)
	text, err := windows.UTF16FromString(pinText(name, pin))
	if err != nil {
		return
	}
	const iconInformation = 0x40
	var answer uint32
	procWTSSendMessage.Call(0, uintptr(session),
		uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)*2),
		uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)*2),
		iconInformation, 120, uintptr(unsafe.Pointer(&answer)), 1)
}
