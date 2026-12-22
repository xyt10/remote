//go:build windows

package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")

// isService tells whether this process is the host that the Windows service
// starts: LocalSystem, but inside the session of the person at the screen.
var isService = sync.OnceValue(func() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
})

// inputDesktop opens the desktop that currently receives input.
func inputDesktop() (h uintptr, err error) {
	const genericAll = 0x10000000
	h, _, err = procOpenInputDesktop.Call(0, 0, genericAll)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

// inputDesktopName is "Default" normally, "Winlogon" while the lock screen,
// the sign-in screen or a UAC prompt is up (only visible to LocalSystem),
// and "" when the desktop cannot be opened.
func inputDesktopName() string {
	h, err := inputDesktop()
	if err != nil {
		return ""
	}
	defer procCloseDesktop.Call(h)
	return desktopName(h)
}

func desktopName(h uintptr) string {
	const uoiName = 2
	var buf [256]uint16
	var n uint32
	r, _, _ := procGetUserObjectInformation.Call(h, uoiName, uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

// desktopBlocked reports that the desktop on screen is one this process may
// not touch.
func desktopBlocked() bool { return inputDesktopName() == "" }

// watchInputDesktop keeps reporting the desktop on screen until ctx ends.
func watchInputDesktop(ctx context.Context, now func(name string)) {
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now(inputDesktopName())
		}
	}
}

// desktopFollower keeps the calling OS thread on the input desktop. The
// goroutine must be locked to its thread.
type desktopFollower struct {
	h    uintptr
	name string
	last time.Time
}

// sync checks for a switch, at most every 100 ms.
func (f *desktopFollower) sync() {
	if f.h != 0 && time.Since(f.last) < 100*time.Millisecond {
		return
	}
	f.last = time.Now()
	h, err := inputDesktop()
	if err != nil {
		return
	}
	name := desktopName(h)
	if f.h != 0 && name == f.name {
		procCloseDesktop.Call(h)
		return
	}
	if r, _, _ := procSetThreadDesktop.Call(h); r == 0 {
		procCloseDesktop.Call(h)
		return
	}
	if f.h != 0 {
		procCloseDesktop.Call(f.h)
	}
	f.h, f.name = h, name
}

func (f *desktopFollower) close() {
	if f.h != 0 {
		procCloseDesktop.Call(f.h)
		f.h = 0
	}
}

// startCaptureProc starts ffmpeg on the input desktop. A process cannot
// change desktops once it draws or captures, and os/exec has no way to
// choose one, so on the secure desktop we create the process ourselves.
func startCaptureProc(ctx context.Context, path string, args []string) (*captureProc, error) {
	name := inputDesktopName()
	var p *captureProc
	var err error
	if name == "" || strings.EqualFold(name, "Default") {
		p, err = execCaptureProc(ctx, path, args)
	} else {
		p, err = startOnDesktop(ctx, path, args, `winsta0\`+name)
	}
	if err != nil {
		return nil, err
	}
	p.desktop = name
	return p, nil
}

func startOnDesktop(ctx context.Context, path string, args []string, desktop string) (*captureProc, error) {
	outR, outW, err := inheritablePipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := inheritablePipe()
	if err != nil {
		outR.Close()
		windows.CloseHandle(outW)
		return nil, err
	}
	fail := func(err error) (*captureProc, error) {
		outR.Close()
		errR.Close()
		return nil, err
	}
	// Only these two handles go to the child; anything else inheritable
	// stays here.
	handles := []windows.Handle{outW, errW}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err == nil {
		defer attrs.Delete()
		err = attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0]))
	}
	defer windows.CloseHandle(outW)
	defer windows.CloseHandle(errW)
	if err != nil {
		return fail(err)
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop, _ = windows.UTF16PtrFromString(desktop)
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	si.StdOutput, si.StdErr = outW, errW
	app, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fail(err)
	}
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{path}, args...)))
	if err != nil {
		return fail(err)
	}
	var pi windows.ProcessInformation
	const flags = windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT
	if err := windows.CreateProcess(app, cmdline, nil, nil, true, flags, nil, nil, &si.StartupInfo, &pi); err != nil {
		return fail(fmt.Errorf("start on %s: %w", desktop, err))
	}
	runtime.KeepAlive(handles)
	windows.CloseHandle(pi.Thread)

	p := &captureProc{stdout: outR, stderr: &bytes.Buffer{}}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		(&limitedWriter{w: p.stderr, n: 4096}).copyFrom(errR)
		errR.Close()
	}()
	var mu sync.Mutex // guards the handle against use after wait closed it
	open := true
	p.kill = func() {
		mu.Lock()
		defer mu.Unlock()
		if open {
			windows.TerminateProcess(pi.Process, 1)
		}
	}
	stop := context.AfterFunc(ctx, p.kill)
	p.wait = func() error {
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		stop()
		<-stderrDone
		outR.Close()
		var code uint32
		windows.GetExitCodeProcess(pi.Process, &code)
		mu.Lock()
		open = false
		windows.CloseHandle(pi.Process)
		mu.Unlock()
		if code != 0 {
			return fmt.Errorf("exit status %d", code)
		}
		return nil
	}
	return p, nil
}

// inheritablePipe returns our read end and the child's write end.
func inheritablePipe() (*os.File, windows.Handle, error) {
	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, 1<<20); err != nil {
		return nil, 0, err
	}
	if err := windows.SetHandleInformation(w, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		windows.CloseHandle(r)
		windows.CloseHandle(w)
		return nil, 0, err
	}
	return os.NewFile(uintptr(r), "pipe"), w, nil
}

// ---- acting as the signed-in user ----

var (
	procImpersonateLoggedOnUser = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateLoggedOnUser")
	errNobodySignedIn           = errors.New("nobody is signed in on this computer")
)

// asUser runs a file operation with the rights of the person signed in at
// the screen. The service runs as LocalSystem, which may read and write
// every file; a client must not get more than the user has.
func asUser(f func(homeDir string) error) error {
	if !isService() {
		return f(homeDir())
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return err
	}
	var token windows.Token
	if err := windows.WTSQueryUserToken(session, &token); err != nil {
		return errNobodySignedIn
	}
	defer token.Close()
	home, err := token.GetUserProfileDirectory()
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	if r, _, err := procImpersonateLoggedOnUser.Call(uintptr(token)); r == 0 {
		runtime.UnlockOSThread()
		return fmt.Errorf("act as the signed-in user: %w", err)
	}
	defer func() {
		// If this fails the thread stays locked, so it ends with this
		// goroutine instead of running other code as the user.
		if windows.RevertToSelf() == nil {
			runtime.UnlockOSThread()
		}
	}()
	return f(home)
}

// ---- Ctrl+Alt+Del ----

// SecureAttentionEvent is the event on which the service process waits: only
// a service in session 0 may send Ctrl+Alt+Del (SendSAS).
const SecureAttentionEvent = `Global\RemoteHostSecureAttention`

func openSASEvent() (windows.Handle, error) {
	if !isService() {
		return 0, syscall.EACCES
	}
	name, _ := windows.UTF16PtrFromString(SecureAttentionEvent)
	return windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
}

func canSecureAttention() bool {
	h, err := openSASEvent()
	if err != nil {
		return false
	}
	windows.CloseHandle(h)
	return true
}

func secureAttention() error {
	h, err := openSASEvent()
	if err != nil {
		return fmt.Errorf("Ctrl+Alt+Del needs the Windows service: %w", err)
	}
	defer windows.CloseHandle(h)
	return windows.SetEvent(h)
}
