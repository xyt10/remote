//go:build windows

package host

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
)

const canPower = true

var procSetSuspendState = windows.NewLazySystemDLL("powrprof.dll").NewProc("SetSuspendState")

// power puts the computer to sleep, or starts it again, or switches it off.
// Programs with unsaved work may hold up the last two, as they do for
// somebody at the computer; the one who watches sees their question.
func power(action string) error {
	switch action {
	case stream.ActionSleep:
		if err := enablePrivilege("SeShutdownPrivilege"); err != nil {
			return err
		}
		failed := make(chan error, 1)
		go func() { // it returns after waking up
			if r, _, err := procSetSuspendState.Call(0, 0, 0); r == 0 {
				failed <- fmt.Errorf("SetSuspendState: %w", err)
			}
		}()
		select {
		case err := <-failed:
			return err
		case <-time.After(2 * time.Second):
			return nil
		}
	case stream.ActionRestart, stream.ActionShutdown:
		how := "/r"
		if action == stream.ActionShutdown {
			how = "/s"
		}
		cmd := exec.Command("shutdown.exe", how, "/t", "0")
		hideWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return errors.Join(err, errors.New(strings.TrimSpace(string(out))))
		}
		return nil
	}
	return errors.New("not supported")
}

func enablePrivilege(name string) error {
	var t windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &t); err != nil {
		return err
	}
	defer t.Close()
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &tp.Privileges[0].Luid); err != nil {
		return err
	}
	return windows.AdjustTokenPrivileges(t, false, &tp, uint32(unsafe.Sizeof(tp)), nil, nil)
}
