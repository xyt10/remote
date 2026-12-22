//go:build windows

package e2e

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/stream"
)

func powershell(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.WaitDelay = 2 * time.Second // what it starts keeps its output open
	out, err := cmd.CombinedOutput()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("%s: %v %s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// secureDesktop tells whether input goes to the lock screen, the sign-in
// screen or an administrator prompt: a program of the user cannot open that
// desktop.
func secureDesktop() bool {
	user32 := windows.NewLazySystemDLL("user32.dll")
	h, _, _ := user32.NewProc("OpenInputDesktop").Call(0, 0, 1)
	if h == 0 {
		return true
	}
	defer user32.NewProc("CloseDesktop").Call(h)
	var name [64]uint16
	const uoiName = 2
	user32.NewProc("GetUserObjectInformationW").Call(h, uoiName, uintptr(unsafe.Pointer(&name[0])), unsafe.Sizeof(name), 0)
	return !strings.EqualFold(windows.UTF16ToString(name[:]), "Default")
}

func onConsole() bool {
	var own uint32
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &own)
	return windows.WTSGetActiveConsoleSessionId() == own
}

// leaveConsole disconnects this session from the screen, which then shows
// the sign-in screen in a new session of its own.
func leaveConsole(t *testing.T) {
	if out, err := exec.Command("tsdiscon").CombinedOutput(); err != nil {
		t.Fatalf("tsdiscon: %v %s", err, out)
	}
	if !within(15*time.Second, func() bool { return !onConsole() && windows.WTSGetActiveConsoleSessionId() != 0xFFFFFFFF }) {
		t.Fatal("the session is still on the console")
	}
}

// testGamepad moves a pad and reads it back the way games do.
func testGamepad(t *testing.T, send func(any)) {
	type state struct {
		packet         uint32
		buttons        uint16
		lt, rt         uint8
		lx, ly, rx, ry int16
	}
	get := windows.NewLazySystemDLL("xinput1_4.dll").NewProc("XInputGetState")
	ev := []byte{16, stream.InputGamepad, 0}
	ev = binary.BigEndian.AppendUint32(ev, stream.PadA|stream.PadLB|stream.PadUp)
	for _, v := range []int16{12000, -8000, -20000, 16000} {
		ev = binary.BigEndian.AppendUint16(ev, uint16(v))
	}
	ev = append(ev, 100, 200)
	send(ev)
	want := state{buttons: 0x1000 | 0x0100 | 0x0001, lt: 100, rt: 200, lx: 12000, ly: 8000, rx: -20000, ry: -16000}
	var got state
	ok := within(25*time.Second, func() bool {
		for i := uintptr(0); i < 4; i++ {
			var s state
			if r, _, _ := get.Call(i, uintptr(unsafe.Pointer(&s))); r == 0 {
				got, s.packet = s, 0
				if s == want {
					return true
				}
			}
		}
		send(ev)
		return false
	})
	t.Logf("gamepad: %+v", got)
	t.Log(powershell(t, `Get-PnpDevice | Where-Object InstanceId -match 'VID_045E|XUSB|VIGEM' | Format-Table Status, Problem, Class, FriendlyName, InstanceId -AutoSize | Out-String -Width 200; 'xusb22.inf: ' + (Test-Path C:\Windows\INF\xusb22.inf)`))
	if _, err := os.Stat(`C:\Windows\INF\xusb22.inf`); err != nil {
		// Windows Server comes without it: nothing can read the gamepad.
		t.Log("this Windows has no driver for Xbox 360 controllers: gamepad NOT tested")
		return
	}
	if !ok {
		t.Errorf("gamepad reads %+v, want %+v", got, want)
	}
	send([]byte{2, stream.InputGamepadOff, 0})
	if !within(5*time.Second, func() bool {
		var s state
		r, _, _ := get.Call(0, uintptr(unsafe.Pointer(&s)))
		return r != 0
	}) {
		t.Error("the gamepad stays connected")
	}
}

const uacFile = `C:\Users\Public\remote-uac.txt`

// setUpUAC makes a user without administrator rights: the runner's own has
// them without being asked.
func setUpUAC(t *testing.T) bool {
	const key = `HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	if v := powershell(t, "(Get-ItemProperty '"+key+"').EnableLUA"); v != "1" {
		t.Logf("UAC is off on this machine (EnableLUA=%s): NOT tested", v)
		return false
	}
	powershell(t, "Set-ItemProperty '"+key+"' ConsentPromptBehaviorUser 1; Set-ItemProperty '"+key+"' PromptOnSecureDesktop 1")
	powershell(t, "net user remoteuac $env:REMOTE_TEST_PASSWORD /add")
	return true
}

// openUAC opens a window of that user with one button, which needs an
// administrator.
func openUAC(t *testing.T) {
	os.Remove(uacFile)
	os.Remove(uacFile + ".log")
	const script = `C:\Users\Public\remote-uac.ps1`
	if err := os.WriteFile(script, []byte(`$log = '`+uacFile+`.log'
trap { "$_" | Out-File $log -Append -Encoding ascii }
Add-Type -AssemblyName System.Windows.Forms
$f = New-Object Windows.Forms.Form -Property @{ Text = 'remote uac'; TopMost = $true; StartPosition = 'Manual'; Left = 0; Top = 0; Width = 400; Height = 400 }
$b = New-Object Windows.Forms.Button -Property @{ Text = 'Needs an administrator'; Dock = 'Fill' }
$b.Add_Click({
  'clicked' | Out-File $log -Append -Encoding ascii
  $i = New-Object Diagnostics.ProcessStartInfo 'cmd.exe', '/c whoami /groups > `+uacFile+`'
  $i.Verb = 'runas'; $i.UseShellExecute = $true; $i.ErrorDialog = $true; $i.ErrorDialogParentHandle = $f.Handle
  [Diagnostics.Process]::Start($i)
})
$f.Controls.Add($b)
$f.Add_Shown({ $f.WindowState = 'Normal'; $f.Activate(); 'ready' | Out-File $log -Append -Encoding ascii })
[void]$f.ShowDialog()
`), 0o644); err != nil {
		t.Error(err)
	}
	powershell(t, `$ErrorActionPreference='Stop'
$c = New-Object PSCredential('remoteuac', (ConvertTo-SecureString $env:REMOTE_TEST_PASSWORD -AsPlainText -Force))
Start-Process powershell.exe -Credential $c -WorkingDirectory C:\Users\Public -ArgumentList '-NoProfile -ExecutionPolicy Bypass -File `+script+`'`)
	// The first program of a new user takes a while to start.
	if !within(90*time.Second, func() bool { return strings.Contains(uacLog(), "ready") }) {
		t.Errorf("the window that needs an administrator does not open: %s", uacLog())
	}
}

// uacLog is what that program had to say.
func uacLog() string {
	b, err := os.ReadFile(uacFile + ".log")
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func uacDone() bool {
	b, _ := os.ReadFile(uacFile)
	return strings.Contains(string(b), "S-1-16-12288") // high integrity
}

// signInUser: Windows offers the last user by itself.
func signInUser(*testing.T) string { return "" }
func leaveAgain(*testing.T)        {}
func secondHost(*testing.T)        {}
