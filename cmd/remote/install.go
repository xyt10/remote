package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// Autostart: `remote install host -control ... -authkey ...` makes the host
// (or client) start at login, using what each OS provides:
//
//	Linux    a systemd user unit tied to the graphical session
//	macOS    a LaunchAgent (runs in the logged-in GUI session, so screen
//	         capture and input work once the permissions are granted),
//	         and for the host a second one for the sign-in screen
//	         (login_darwin.go), unless -as-user is given
//	Windows  a service for the host, which also reaches the sign-in screen,
//	         the lock screen and administrator prompts (service_windows.go);
//	         for the client, or with -as-user, a scheduled task at logon

func autostartName(role string) string { return "remote-" + role }

func checkRole(args []string) (string, []string, error) {
	if len(args) == 0 || (args[0] != "host" && args[0] != "client") {
		return "", nil, errors.New("用法: remote install host|client [参数...]  /  remote uninstall host|client")
	}
	return args[0], args[1:], nil
}

// completeArgs adds settings that came from the environment or from the start
// page, which the autostarted process may not see.
func completeArgs(role string, args []string) []string {
	has := func(name string) bool {
		for _, a := range args {
			if a == "-"+name || a == "--"+name || strings.HasPrefix(a, "-"+name+"=") || strings.HasPrefix(a, "--"+name+"=") {
				return true
			}
		}
		return false
	}
	out := append([]string(nil), args...)
	control, authKey := joinDefaults()
	if !has("control") && control != "" {
		out = append(out, "-control", control)
	}
	// A join code brings its own key.
	if !has("authkey") && authKey != "" && !slices.ContainsFunc(out, func(a string) bool { return strings.Contains(a, "#") }) {
		out = append(out, "-authkey", authKey)
	}
	if role == "client" && !has("open") {
		out = append(out, "-open=false")
	}
	return out
}

func runInstall(args []string) error {
	role, rest, err := checkRole(args)
	if err != nil {
		return err
	}
	// Options of the installation rather than of the host.
	asUser, wake := false, true
	rest = slices.DeleteFunc(slices.Clone(rest), func(a string) bool {
		switch a {
		case "-as-user", "--as-user":
			asUser = true
		case "-no-wake", "--no-wake":
			wake = false
		default:
			return false
		}
		return true
	})
	rest = completeArgs(role, rest)
	// Validate the flags now rather than failing silently at next login.
	if err := validateFlags(role, rest); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = filepath.EvalSymlinks(exe)
	if runtime.GOOS == "windows" && role == "host" && !asUser {
		err := installHostService(rest, wake)
		if !errors.Is(err, errNoAdmin) {
			return err
		}
		fmt.Println("没有得到管理员权限，改为登录后以普通方式运行：锁屏、登录界面和管理员确认框会看不到。想要完整功能，请重新运行并在确认框里点\"是\"。")
	}
	if role == "host" {
		// Drivers need someone at the machine to approve them; this is the
		// moment. A missing one only disables that feature.
		if err := runSetup(nil); err != nil {
			fmt.Println("（继续设置自启；以后可以再运行 remote setup）")
		}
	}
	switch runtime.GOOS {
	case "linux":
		return installSystemd(role, exe, rest)
	case "darwin":
		return installLaunchAgent(role, exe, rest, !asUser, wake)
	case "windows":
		return installTask(role, exe, rest)
	}
	return fmt.Errorf("autostart is not supported on %s", runtime.GOOS)
}

func runUninstall(args []string) error {
	role, _, err := checkRole(args)
	if err != nil {
		return err
	}
	switch runtime.GOOS {
	case "linux":
		unit := systemdUnitPath(role)
		run("systemctl", "--user", "disable", "--now", filepath.Base(unit))
		os.Remove(unit)
		run("systemctl", "--user", "daemon-reload")
	case "darwin":
		plist := launchAgentPath(role)
		exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/com.remote.%s", os.Getuid(), role)).Run()
		os.Remove(plist)
		if role == "host" {
			if err := uninstallLoginHost(); err != nil {
				fmt.Println("登录界面的部分没有删掉:", err)
			}
		}
		removeApp()
	case "windows":
		if role == "host" && serviceExists() {
			if err := uninstallHostService(); err != nil {
				return err
			}
		}
		removeTask(role)
	default:
		return fmt.Errorf("autostart is not supported on %s", runtime.GOOS)
	}
	fmt.Printf("已取消 %s 的开机自启\n", role)
	return nil
}

func validateFlags(role string, args []string) error {
	fs := flagSetFor(role)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("参数有误: %w", err)
	}
	c, a := normalizeControl(fs.Lookup("control").Value.String(), fs.Lookup("authkey").Value.String())
	if c == "" || a == "" {
		return errors.New("自启需要写明 -control 和 -authkey")
	}
	return nil
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// ---- Linux: systemd user unit ----

func systemdUnitPath(role string) string {
	dir, _ := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user", autostartName(role)+".service")
}

func systemdQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "%", "%%")
	return `"` + s + `"`
}

func installSystemd(role, exe string, args []string) error {
	parts := []string{systemdQuote(exe), role}
	for _, a := range args {
		parts = append(parts, systemdQuote(a))
	}
	unit := fmt.Sprintf(`[Unit]
Description=Remote %s
After=graphical-session.target network-online.target
PartOf=graphical-session.target

[Service]
ExecStart=%s
Restart=always
RestartSec=3

[Install]
WantedBy=graphical-session.target
`, role, strings.Join(parts, " "))
	path := systemdUnitPath(role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
		return err
	}
	fmt.Println("已写入", path)
	if _, err := exec.LookPath("systemctl"); err != nil {
		fmt.Println("没有 systemctl：请用你的桌面环境的自启动设置运行上面的命令")
		return nil
	}
	run("systemctl", "--user", "daemon-reload")
	if err := run("systemctl", "--user", "enable", "--now", filepath.Base(path)); err != nil {
		return fmt.Errorf("systemctl enable: %w", err)
	}
	fmt.Printf("已设为登录后自动运行。日志: journalctl --user -u %s -f\n", filepath.Base(path))
	return nil
}

// ---- macOS: LaunchAgent ----

func launchAgentPath(role string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", "com.remote."+role+".plist")
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

func installLaunchAgent(role, exe string, args []string, signIn, wake bool) error {
	exe, err := installApp(exe)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	logPath := filepath.Join(home, "Library", "Logs", autostartName(role)+".log")
	var b strings.Builder
	for _, a := range append([]string{exe, role}, args...) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscape(a))
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.remote.%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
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
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, role, b.String(), appID, xmlEscape(logPath), xmlEscape(logPath))
	path := launchAgentPath(role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
		return err
	}
	if role == "host" && signIn {
		addLoginHost(exe, args, wake)
	}
	if err := loadLaunchAgent("com.remote."+role, path); err != nil {
		return err
	}
	fmt.Println("已设为登录后自动运行:", path)
	fmt.Println("日志:", logPath)
	if role == "host" {
		fmt.Println("现在 macOS 会请你在 系统设置 > 隐私与安全性 里给 Remote 打开「屏幕录制」和「辅助功能」，打开后自动生效。")
		fmt.Println("第一次连接时，配对 PIN 会弹在这台 Mac 的屏幕上，也可以在 http://127.0.0.1:47990 看到。")
	}
	return nil
}

// loadLaunchAgent starts the agent in the user's session on the screen, also
// when this runs in another one (over SSH). Without such a session it starts
// at the next login.
func loadLaunchAgent(label, path string) error {
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	exec.Command("launchctl", "bootout", domain+"/"+label).Run() // ignore: not loaded yet
	exec.Command("launchctl", "enable", domain+"/"+label).Run()
	var out []byte
	var err error
	for range 10 { // refused while the old one is still leaving
		if out, err = exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput(); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	if exec.Command("launchctl", "print", domain).Run() != nil {
		fmt.Println("你现在没有登录到这台 Mac 的桌面，下次登录后自动运行。")
		return nil
	}
	return fmt.Errorf("launchctl bootstrap: %w: %s", err, bytes.TrimSpace(out))
}

// ---- Windows: scheduled task ----

func taskName(role string) string { return "Remote " + role }

func autostartArgsPath(role string) string {
	return filepath.Join(defaultStateDir(role), "autostart.json")
}

// taskXML defines the logon task. A plain `schtasks /Create /SC ONLOGON`
// inherits Task Scheduler defaults that do not suit a server: it would not
// start on battery, stop when unplugged, be killed after 72 hours and run at
// below-normal priority.
func taskXML(exe, role, runLevel string) string {
	user := os.Getenv("USERNAME")
	if d := os.Getenv("USERDOMAIN"); d != "" {
		user = d + `\` + user
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Remote %[2]s</Description></RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled><UserId>%[3]s</UserId></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author"><UserId>%[3]s</UserId><LogonType>InteractiveToken</LogonType><RunLevel>%[4]s</RunLevel></Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>%[1]s</Command><Arguments>autostart %[2]s</Arguments></Exec>
  </Actions>
</Task>
`, xmlEscape(exe), role, xmlEscape(user), runLevel)
}

// utf16File encodes s as UTF-16LE with a byte order mark, the encoding
// schtasks expects for /XML.
func utf16File(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2, 2+2*len(u))
	b[0], b[1] = 0xFF, 0xFE
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

// removeTask stops and deletes the logon task, if there is one.
func removeTask(role string) {
	if exec.Command("schtasks", "/Query", "/TN", taskName(role)).Run() != nil {
		return
	}
	exec.Command("schtasks", "/End", "/TN", taskName(role)).Run()
	run("schtasks", "/Delete", "/F", "/TN", taskName(role))
	os.Remove(autostartArgsPath(role))
}

func installTask(role, exe string, args []string) error {
	exe, err := userProgram(exe)
	if err != nil {
		return err
	}
	// The command line of a task is limited to 261 characters, so the
	// arguments live in a file and the task runs `remote autostart <role>`.
	path := autostartArgsPath(role)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(args)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	xmlPath := filepath.Join(filepath.Dir(path), "task.xml")
	defer os.Remove(xmlPath)
	create := func(runLevel string) error {
		if err := os.WriteFile(xmlPath, utf16File(taskXML(exe, role, runLevel)), 0o600); err != nil {
			return err
		}
		return run("schtasks", "/Create", "/F", "/TN", taskName(role), "/XML", xmlPath)
	}
	if err := create("HighestAvailable"); err != nil {
		fmt.Println("没有管理员权限，改为普通权限运行（这样无法操作以管理员身份运行的窗口；用管理员终端重新执行 install 可以解决）")
		if err := create("LeastPrivilege"); err != nil {
			return fmt.Errorf("schtasks: %w", err)
		}
	}
	run("schtasks", "/Run", "/TN", taskName(role))
	fmt.Printf("已设为登录后自动运行（任务计划程序 \"%s\"）。日志: %s\n", taskName(role), filepath.Join(defaultStateDir(role), "remote.log"))
	return nil
}

// runAutostart is what the Windows task runs: it reads the saved arguments,
// detaches from the console window and logs to a file.
func runAutostart(ctx context.Context, args []string) error {
	role, _, err := checkRole(args)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(autostartArgsPath(role))
	if err != nil {
		return err
	}
	var saved []string
	if err := json.Unmarshal(b, &saved); err != nil {
		return err
	}
	logTo(filepath.Join(defaultStateDir(role), "remote.log"))
	hideConsole()
	return keepRunning(ctx, role, func() error {
		if role == "host" {
			return runHost(ctx, saved)
		}
		return runClient(ctx, saved)
	})
}

// keepRunning keeps going like a service: at startup the network is often
// not up yet, and neither Task Scheduler nor our own service should have to
// start a new process for that. It returns when ctx is done, or with
// errUpdated.
func keepRunning(ctx context.Context, role string, f func() error) error {
	backoff := 5 * time.Second
	for {
		start := time.Now()
		err := f()
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errUpdated) {
			return err
		}
		if time.Since(start) > 5*time.Minute {
			backoff = 5 * time.Second
		}
		log.Printf("autostart: %s stopped (%v), restarting in %v", role, err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}
