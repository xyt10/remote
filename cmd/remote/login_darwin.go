//go:build darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/update"
)

// The sign-in screen of a Mac belongs to no user, so the LaunchAgent of one
// does not run there: after a restart nobody could connect until someone had
// signed in at the machine. A LaunchAgent for the "LoginWindow" session
// does, as root. It appears as the same device as the user's host, and the
// two take turns: whoever owns the screen is online.
//
// As it runs as root, everything it uses is in places only root can write
// to, it takes over no option that names a program or a file, and it offers
// neither files nor the clipboard.

const (
	loginDir   = "/Library/Application Support/Remote"
	loginPlist = "/Library/LaunchAgents/com.remote.host.login.plist"
	loginLog   = "/Library/Logs/remote-host-login.log"
)

// loginConfig is loginDir/login.json.
type loginConfig struct {
	State string   `json:"state"` // of the user's host: device key and pairings
	Args  []string `json:"args"`
	Wake  bool     `json:"wake"` // let the network wake this Mac
}

// loginOptions are the host's options that also hold on the sign-in screen.
var loginOptions = []string{"control", "authkey", "name", "port", "force-relay", "encoder", "gop", "fec", "no-input", "awake"}

func loginInstalled() bool {
	_, err := os.Stat(loginPlist)
	return err == nil
}

// asRoot runs this program as root, after asking for an administrator's
// password unless that is not necessary.
func asRoot(exe string, args ...string) error {
	var cmd *exec.Cmd
	switch {
	case os.Geteuid() == 0:
		cmd = exec.Command(exe, args...)
	case exec.Command("/usr/bin/sudo", "-n", "true").Run() == nil, isTerminal(os.Stdin):
		cmd = exec.Command("/usr/bin/sudo", append([]string{exe}, args...)...)
	default:
		var line []string
		for _, a := range append([]string{exe}, args...) {
			line = append(line, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
		}
		script := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(strings.Join(line, " "))
		cmd = exec.Command("/usr/bin/osascript", "-e",
			`do shell script "`+script+`" with prompt "Remote 需要管理员权限，才能在没有人登录时（比如重启后）也能连上这台 Mac。" with administrator privileges`)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}

// installLoginHost makes the host available on the sign-in screen, too.
// exe is the installed program, args are those of the user's host.
func installLoginHost(exe string, args []string, wake bool) error {
	var o hostOpts
	fs := hostFlagSet(&o)
	fs.Init("host", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := loginConfig{Wake: wake}
	var err error
	if cfg.State, err = filepath.Abs(o.nf.state); err != nil {
		return err
	}
	fs.Visit(func(f *flag.Flag) {
		if slices.Contains(loginOptions, f.Name) {
			cfg.Args = append(cfg.Args, "-"+f.Name+"="+f.Value.String())
		}
	})
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	// By way of a file: a command line is visible to everybody.
	tmp, err := os.CreateTemp("", "remote-login-*.json") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return asRoot(exe, "install-login", tmp.Name())
}

// runInstallLogin does the part of installLoginHost that needs root.
func runInstallLogin(args []string) error {
	if len(args) != 1 || os.Geteuid() != 0 {
		return errors.New("install-login is run by `remote install host`")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	var cfg loginConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	bundle, ok := strings.CutSuffix(exe, "/Contents/MacOS/remote")
	if !ok {
		return fmt.Errorf("%s is not inside Remote.app", exe)
	}
	if err := os.MkdirAll(loginDir, 0o755); err != nil {
		return err
	}
	if err := os.Chown(loginDir, 0, 0); err != nil {
		return err
	}
	if err := os.Chmod(loginDir, 0o755); err != nil {
		return err
	}
	// A copy is the same program to macOS, with the same permissions.
	app := filepath.Join(loginDir, "Remote.app")
	if err := os.RemoveAll(app + ".new"); err != nil {
		return err
	}
	if out, err := exec.Command("/usr/bin/ditto", bundle, app+".new").CombinedOutput(); err != nil {
		return fmt.Errorf("ditto: %w: %s", err, out)
	}
	if out, err := exec.Command("/usr/sbin/chown", "-R", "root:wheel", app+".new").CombinedOutput(); err != nil {
		return fmt.Errorf("chown: %w: %s", err, out)
	}
	if out, err := exec.Command("/bin/chmod", "-R", "go-w", app+".new").CombinedOutput(); err != nil {
		return fmt.Errorf("chmod: %w: %s", err, out)
	}
	if err := os.RemoveAll(app); err != nil {
		return err
	}
	if err := os.Rename(app+".new", app); err != nil {
		return err
	}
	if err := writeRootFile(filepath.Join(loginDir, "login.json"), b, 0o600); err != nil {
		return err
	}
	if !cfg.Wake {
		restoreWake()
	} else if err := allowWake(); err != nil {
		fmt.Println("  ✗ 没能打开「唤醒以供网络访问」（不影响其他功能）:", err)
	}
	// launchd starts it with the next sign-in screen.
	return writeRootFile(loginPlist, []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.remote.host.login</string>
	<key>LimitLoadToSessionType</key>
	<string>LoginWindow</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>login-host</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>AssociatedBundleIdentifiers</key>
	<string>%s</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>HOME</key>
		<string>/var/root</string>
		<key>PATH</key>
		<string>/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>
</dict>
</plist>
`, xmlEscape(filepath.Join(app, "Contents", "MacOS", "remote")), appID)), 0o644)
}

// writeRootFile replaces a file as a whole, with exactly this mode.
func writeRootFile(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".new"
	os.Remove(tmp)
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func uninstallLoginHost() error {
	if !loginInstalled() {
		return nil
	}
	return asRoot(filepath.Join(loginDir, "Remote.app", "Contents", "MacOS", "remote"), "uninstall-login")
}

func runUninstallLogin() error {
	if os.Geteuid() != 0 {
		return errors.New("uninstall-login is run by `remote uninstall host`")
	}
	restoreWake()
	return errors.Join(os.Remove(loginPlist), os.RemoveAll(loginDir))
}

// runLoginHost is the host of the sign-in screen.
func runLoginHost(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("login-host is run by launchd")
	}
	logTo(loginLog)
	var cfg loginConfig
	b, err := os.ReadFile(filepath.Join(loginDir, "login.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	var o hostOpts
	fs := hostFlagSet(&o)
	fs.Init("host", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(cfg.Args); err != nil {
		return err
	}
	state := filepath.Join(loginDir, "state")
	o.nf.state, o.admin, o.audio, o.signIn = state, "", "off", true
	o.noFiles, o.noClipboard = true, true
	log.Print("login: the sign-in screen is there")
	o.busy = new(atomic.Pointer[host.Host])
	go followVersion(ctx, filepath.Join(cfg.State, versionFile), o.busy)
	return takeTurns(ctx, 0, func(ctx context.Context) error {
		// The same device as the user's host, with the pairings of today.
		if err := os.MkdirAll(state, 0o700); err != nil {
			return err
		}
		for _, name := range []string{"node.key", "paired.json", "password.key"} {
			b, err := os.ReadFile(filepath.Join(cfg.State, name))
			if errors.Is(err, os.ErrNotExist) && name != "node.key" {
				os.Remove(filepath.Join(state, name))
				continue
			}
			if err != nil {
				return err
			}
			if err := writeRootFile(filepath.Join(state, name), b, 0o600); err != nil {
				return err
			}
		}
		return serveHost(ctx, &o)
	})
}

// followVersion updates this copy of the program, which only root can
// change, once the user's has been updated. The user's says no more than
// that it is time: what gets installed is the newest release.
func followVersion(ctx context.Context, path string, h *atomic.Pointer[host.Host]) {
	time.Sleep(10 * time.Second) // whoever waits for the sign-in screen comes first
	for ctx.Err() == nil {
		sleep := time.After(time.Minute)
		if f, err := os.Open(path); err == nil {
			b, _ := io.ReadAll(io.LimitReader(f, 64))
			f.Close()
			if cur := h.Load(); update.Newer(string(b), version) && cur != nil && cur.Status() == "idle" {
				v, err := updateSelf(ctx, nil, nil)
				if err == nil {
					log.Printf("login: updated from %s to %s", version, v)
					os.Exit(0) // launchd starts the new one
				}
				log.Printf("login: update: %v", err)
				sleep = time.After(30 * time.Minute)
			}
		}
		select {
		case <-ctx.Done():
		case <-sleep:
		}
	}
}

// screenOwner is the user whose session is on the screen; 0 is the sign-in
// screen.
func screenOwner() int {
	st, err := os.Stat("/dev/console")
	if err != nil {
		return -1
	}
	return int(st.Sys().(*syscall.Stat_t).Uid)
}

// takeTurns runs the host whenever uid owns the screen.
func takeTurns(ctx context.Context, uid int, serve func(context.Context) error) error {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		for screenOwner() != uid {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
			}
		}
		turn, end := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- serve(turn) }()
		running := true
		var err error
		for running {
			select {
			case err = <-done:
				running = false
			case <-tick.C:
				if screenOwner() != uid && turn.Err() == nil {
					log.Print("host: another session has the screen now")
					end()
				}
			}
		}
		end()
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errUpdated) {
			return err
		}
		if err != nil {
			// Most likely the other one is not quite gone.
			log.Printf("host: %v, trying again", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// serveInTurn runs the user's host; it makes room for the one of the
// sign-in screen, if there is one.
func serveInTurn(ctx context.Context, o *hostOpts) error {
	if !loginInstalled() {
		return serveHost(ctx, o)
	}
	return takeTurns(ctx, os.Getuid(), func(ctx context.Context) error { return serveHost(ctx, o) })
}

// diskLocked tells whether FileVault is on.
func diskLocked() bool {
	out, _ := exec.Command("/usr/bin/fdesetup", "status").Output()
	return strings.Contains(string(out), "FileVault is On")
}

// addLoginHost is the last step of `remote install host`.
func addLoginHost(exe string, args []string, wake bool) {
	fmt.Println("要在没有人登录时（比如重启后停在登录界面）也能连上，需要一次管理员密码：")
	if err := installLoginHost(exe, args, wake); err != nil {
		fmt.Printf("没有装上登录界面的部分（%v）：登录之后才能连上。以后可以再运行 remote install host。\n", err)
		return
	}
	fmt.Println("登录界面也能远程操作了。")
	if diskLocked() {
		fmt.Println("注意：这台 Mac 开了「文件保险箱」。重启后要先在它面前输一次密码解锁磁盘，在那之前没有网络，任何远程软件都连不上。")
	}
}
