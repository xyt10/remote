package main

import (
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
	"strings"
)

// Autostart: `remote install host -control ... -authkey ...` makes the host
// (or client) start at login, using what each OS provides:
//
//	Linux    a systemd user unit tied to the graphical session
//	macOS    a LaunchAgent (runs in the logged-in GUI session, so screen
//	         capture and input work once the permissions are granted)
//	Windows  a scheduled task at logon with highest privileges, so the host
//	         can also control elevated (administrator) windows

func autostartName(role string) string { return "remote-" + role }

func checkRole(args []string) (string, []string, error) {
	if len(args) == 0 || (args[0] != "host" && args[0] != "client") {
		return "", nil, errors.New("用法: remote install host|client [参数...]  /  remote uninstall host|client")
	}
	return args[0], args[1:], nil
}

// completeArgs adds settings that came from the environment, which the
// autostarted process will not have.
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
	if !has("control") && os.Getenv("REMOTE_CONTROL") != "" {
		out = append(out, "-control", os.Getenv("REMOTE_CONTROL"))
	}
	if !has("authkey") && os.Getenv("REMOTE_AUTHKEY") != "" {
		out = append(out, "-authkey", os.Getenv("REMOTE_AUTHKEY"))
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
	switch runtime.GOOS {
	case "linux":
		return installSystemd(role, exe, rest)
	case "darwin":
		return installLaunchAgent(role, exe, rest)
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
		run("launchctl", "unload", "-w", plist)
		os.Remove(plist)
	case "windows":
		run("schtasks", "/Delete", "/F", "/TN", taskName(role))
		os.Remove(autostartArgsPath(role))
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
	c, a := fs.Lookup("control").Value.String(), fs.Lookup("authkey").Value.String()
	if c == "" || a == "" {
		return errors.New("自启需要写明 -control 和 -authkey")
	}
	return nil
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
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

func installLaunchAgent(role, exe string, args []string) error {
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
`, role, b.String(), xmlEscape(logPath), xmlEscape(logPath))
	path := launchAgentPath(role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
		return err
	}
	run("launchctl", "unload", path) // ignore: not loaded yet
	if err := run("launchctl", "load", "-w", path); err != nil {
		return fmt.Errorf("launchctl load: %w", err)
	}
	fmt.Println("已设为登录后自动运行:", path)
	fmt.Println("日志:", logPath)
	if role == "host" {
		fmt.Println("第一次运行时，请在 系统设置 > 隐私与安全性 里给它「屏幕录制」和「辅助功能」权限，然后 launchctl kickstart -k gui/$(id -u)/com.remote.host")
	}
	return nil
}

// ---- Windows: scheduled task ----

func taskName(role string) string { return "Remote " + role }

func autostartArgsPath(role string) string {
	return filepath.Join(defaultStateDir(role), "autostart.json")
}

func installTask(role, exe string, args []string) error {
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
	tr := fmt.Sprintf(`"%s" autostart %s`, exe, role)
	base := []string{"/Create", "/F", "/TN", taskName(role), "/SC", "ONLOGON", "/TR", tr}
	if err := run("schtasks", append(base, "/RL", "HIGHEST")...); err != nil {
		fmt.Println("没有管理员权限，改为普通权限运行（这样无法操作以管理员身份运行的窗口；用管理员终端重新执行 install 可以解决）")
		if err := run("schtasks", base...); err != nil {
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
	f, err := os.OpenFile(filepath.Join(defaultStateDir(role), "remote.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		log.SetOutput(f)
		os.Stdout, os.Stderr = f, f
	}
	hideConsole()
	if role == "host" {
		return runHost(ctx, saved)
	}
	return runClient(ctx, saved)
}
