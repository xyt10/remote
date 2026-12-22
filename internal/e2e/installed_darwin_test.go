//go:build darwin

package e2e

import (
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ebitengine/purego"
)

// secureDesktop tells whether the session on the screen is locked.
func secureDesktop() bool {
	out, _ := exec.Command("ioreg", "-n", "Root", "-d1", "-a").Output()
	for _, session := range strings.Split(string(out), "<dict>") {
		has := func(key string) bool {
			_, after, ok := strings.Cut(session, "<key>"+key+"</key>")
			return ok && strings.HasPrefix(strings.TrimSpace(after), "<true/>")
		}
		if has("kCGSSessionOnConsoleKey") && has("CGSSessionScreenIsLocked") {
			return true
		}
	}
	return false
}

// screenOwner is the user whose session is on the screen, root for the
// sign-in screen.
func screenOwner() string {
	st, err := os.Stat("/dev/console")
	if err != nil {
		return err.Error()
	}
	uid := strconv.Itoa(int(st.Sys().(*syscall.Stat_t).Uid))
	if u, err := user.LookupId(uid); err == nil {
		return u.Username
	}
	return uid
}

// signInUser is a user that the script made, with REMOTE_TEST_PASSWORD.
func signInUser(*testing.T) string { return "remotetest" }

func onConsole() bool { return screenOwner() == "remotetest" }

// leaveConsole shows the sign-in screen, as after a start. The user of this
// test stays signed in behind it: the test runs in that session.
func leaveConsole(t *testing.T) {
	lib, err := purego.Dlopen("/System/Library/PrivateFrameworks/login.framework/login", purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	sym, err := purego.Dlsym(lib, "SACSwitchToLoginWindow")
	if err != nil {
		t.Fatal(err)
	}
	r, _, _ := purego.SyscallN(sym)
	t.Logf("SACSwitchToLoginWindow: %d", int32(r))
	if !within(30*time.Second, func() bool { return screenOwner() == "root" }) {
		t.Fatalf("the sign-in screen does not show: the screen belongs to %s", screenOwner())
	}
}

// secondHost installs the host for that user, in the session on the screen.
func secondHost(t *testing.T) {
	u, err := user.Lookup("remotetest")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Second) // the first sign-in of a user
	out, err := exec.Command("sudo", "launchctl", "asuser", u.Uid, "sudo", "-u", "remotetest", "-H",
		"/Users/Shared/remote-bin", "install", "host", "-as-user", "-encoder", "libx264", "-name", "second",
		"-control", os.Getenv("REMOTE_CONTROL"), "-authkey", os.Getenv("REMOTE_AUTHKEY")).CombinedOutput()
	t.Logf("install: %v %s", err, out)
	if err != nil {
		t.Fatal(err)
	}
}

// leaveAgain is leaveConsole for that user: it works from their session only.
func leaveAgain(t *testing.T) {
	u, err := user.Lookup("remotetest")
	if err != nil {
		t.Fatal(err)
	}
	const exe = "/Users/Shared/remote-e2e.test"
	if out, err := exec.Command("cp", os.Args[0], exe).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	cmd := exec.Command("sudo", "launchctl", "asuser", u.Uid, "sudo", "-u", "remotetest", "-H",
		"env", "REMOTE_LEAVE_CONSOLE=1", exe, "-test.run=^TestLeaveConsole$", "-test.v")
	cmd.Dir = "/"
	out, err := cmd.CombinedOutput()
	t.Logf("%v %s", err, out)
	if err != nil || screenOwner() != "root" {
		t.Fatalf("the sign-in screen does not show: the screen belongs to %s", screenOwner())
	}
}

func TestLeaveConsole(t *testing.T) {
	if os.Getenv("REMOTE_LEAVE_CONSOLE") == "" {
		t.Skip("part of TestInstalledHost")
	}
	leaveConsole(t)
}

func testGamepad(*testing.T, func(any)) {}
func setUpUAC(*testing.T) bool          { return false }
func openUAC(*testing.T)                {}
func uacDone() bool                     { return false }
func uacLog() string                    { return "" }
