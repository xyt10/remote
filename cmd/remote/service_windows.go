//go:build windows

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
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/xyt10/remote/internal/bundle"
	"github.com/xyt10/remote/internal/host"
)

// The Windows service. Only LocalSystem can see and use the sign-in screen,
// the lock screen and administrator (UAC) prompts, so an installed host runs
// as a service, like Sunshine, TeamViewer and the others:
//
//	remote service          the service itself, in session 0, which has no
//	                        screen: it only keeps a worker running in the
//	                        session that is on the screen, and sends
//	                        Ctrl+Alt+Del, which only a service may do
//	remote service-worker   the host, as LocalSystem in that session
//
// The service runs a copy of this program in Program Files and keeps its
// state next to it, readable by administrators only: anything that an
// ordinary program could change must not run as LocalSystem.

const (
	serviceName      = "RemoteHost"
	stopEventName    = `Global\RemoteHostStop`
	firewallRuleName = "Remote host"
	policyKey        = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	policyValue      = "SoftwareSASGeneration"
)

func serviceDir() (string, error) {
	pf, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(pf, "Remote"), nil
}

func serviceStateDir() (string, error) {
	d, err := serviceDir()
	return filepath.Join(d, "host"), err
}

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// system runs a program of Windows itself, quietly.
func system(name string, args ...string) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	out, err := exec.Command(filepath.Join(dir, name), args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func serviceExists() bool {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	name, _ := windows.UTF16PtrFromString(serviceName)
	s, err := windows.OpenService(m, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	windows.CloseServiceHandle(s)
	return true
}

func serviceRunning() bool {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	name, _ := windows.UTF16PtrFromString(serviceName)
	h, err := windows.OpenService(m, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	s := mgr.Service{Name: serviceName, Handle: h}
	defer s.Close()
	st, err := s.Query()
	return err == nil && st.State == svc.Running
}

// ---- install ----

// serviceArgs makes the host's arguments independent of who runs it and
// from where, and returns the state directory they named.
func serviceArgs(args []string) (out []string, state string, err error) {
	var o hostOpts
	fs := hostFlagSet(&o)
	fs.Init("host", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return nil, "", err
	}
	var bad error
	fs.Visit(func(f *flag.Flag) {
		v := f.Value.String()
		switch f.Name {
		case "state": // the service has its own
			return
		case "files-dir":
			if v, bad = filepath.Abs(v); bad != nil {
				return
			}
		case "ffmpeg":
			return
		}
		out = append(out, "-"+f.Name+"="+v)
	})
	if bad != nil {
		return nil, "", bad
	}
	if o.ffmpeg != "auto" || !bundle.Has(bundle.FFmpeg) {
		// The service has another PATH than the user.
		name := o.ffmpeg
		if name == "auto" {
			name = "ffmpeg"
		}
		if p, err := exec.LookPath(name); err == nil {
			if p, err = filepath.Abs(p); err != nil {
				return nil, "", err
			}
			out = append(out, "-ffmpeg="+p)
		} else if o.ffmpeg != "auto" {
			return nil, "", err
		}
	}
	return out, o.nf.state, nil
}

var errNoAdmin = errors.New("没有得到管理员权限")

// installHostService installs the service, asking for administrator rights
// if this process has none.
func installHostService(args []string, wake bool) error {
	args, state, err := serviceArgs(args)
	if err != nil {
		return err
	}
	if state, err = filepath.Abs(state); err != nil {
		return err
	}
	if elevated() {
		return installServiceElevated(state, args, wake)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Println("安装成 Windows 服务需要管理员权限：请在弹出的确认框里点\"是\"。")
	params := windows.ComposeCommandLine(append([]string{"install-service", "-from", state, fmt.Sprintf("-wake=%v", wake), "--"}, args...))
	code, err := runElevated(exe, params)
	if err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return errNoAdmin
		}
		return err
	}
	if code != 0 {
		return fmt.Errorf("安装服务失败（退出码 %d）", code)
	}
	printServiceInfo()
	return nil
}

func printServiceInfo() {
	dir, _ := serviceStateDir()
	fmt.Println("已装成 Windows 服务：开机就运行，登录界面、锁屏和管理员确认框都能远程操作。")
	fmt.Println("第一次连接时，配对 PIN 会弹在这台电脑的屏幕上，也可以在 http://127.0.0.1:47990 看到。")
	fmt.Println("日志（管理员可读）:", filepath.Join(dir, "remote.log"))
}

// runInstallService is the part that needs administrator rights:
// remote install-service -from <user's state dir> -- <host args>
func runInstallService(args []string) (err error) {
	defer func() {
		if err != nil {
			// This is a console window of its own that closes with us.
			fmt.Println("安装失败:", err)
			fmt.Println("按回车键关闭…")
			fmt.Scanln()
		}
	}()
	fs := flag.NewFlagSet("install-service", flag.ContinueOnError)
	from := fs.String("from", "", "")
	wake := fs.Bool("wake", true, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !elevated() {
		return errNoAdmin
	}
	return installServiceElevated(*from, fs.Args(), *wake)
}

func installServiceElevated(from string, args []string, wake bool) error {
	if err := runSetup(nil); err != nil {
		fmt.Println("（继续安装服务；以后可以再运行 remote setup）")
	}
	dir, err := serviceDir()
	if err != nil {
		return err
	}
	state := filepath.Join(dir, "host")
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()

	// Make room: stop an older version of the service, and the logon task
	// earlier versions used.
	old, err := m.OpenService(serviceName)
	if err == nil {
		stopService(old)
		defer old.Close()
	} else {
		old = nil
	}
	removeTask("host")

	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	if err := adminsOnly(state); err != nil {
		return fmt.Errorf("保护 %s: %w", state, err)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	target := filepath.Join(dir, "remote.exe")
	if err := installExe(exe, target); err != nil {
		return err
	}
	// Keep the identity and the paired devices of a host that ran as the
	// user before.
	if _, err := os.Stat(filepath.Join(state, "node.key")); errors.Is(err, os.ErrNotExist) && from != "" {
		for _, f := range []string{"node.key", "paired.json", "password.key"} {
			if b, err := os.ReadFile(filepath.Join(from, f)); err == nil {
				if err := os.WriteFile(filepath.Join(state, f), b, 0o600); err != nil {
					return err
				}
			}
		}
	}
	b, _ := json.Marshal(args)
	if err := os.WriteFile(filepath.Join(state, "args.json"), b, 0o600); err != nil {
		return err
	}

	system("netsh.exe", "advfirewall", "firewall", "delete", "rule", "name="+firewallRuleName)
	if err := system("netsh.exe", "advfirewall", "firewall", "add", "rule", "name="+firewallRuleName,
		"dir=in", "action=allow", "protocol=udp", "profile=any", "program="+target); err != nil {
		fmt.Println("  ✗ 没能添加防火墙规则（不影响使用，只是更可能走中继）:", err)
	}
	if err := allowSAS(state); err != nil {
		fmt.Println("  ✗ 远程 Ctrl+Alt+Del 不可用:", err)
	}
	if !wake {
		restoreWake(state)
	} else if err := allowWake(state); err != nil {
		fmt.Println("  ✗ 没能打开远程开机需要的设置（不影响其他功能）:", err)
	}

	cfg := mgr.Config{
		DisplayName:  "Remote host",
		Description:  "让已配对的设备远程查看和操作这台电脑（包括登录界面和锁屏）。",
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal,
		Dependencies: []string{"Tcpip"},
	}
	s := old
	if s == nil {
		if s, err = m.CreateService(serviceName, target, cfg, "service"); err != nil {
			return err
		}
		defer s.Close()
	} else {
		cur, err := s.Config()
		if err != nil {
			return err
		}
		cur.DisplayName, cur.Description, cur.StartType = cfg.DisplayName, cfg.Description, cfg.StartType
		cur.BinaryPathName = windows.ComposeCommandLine([]string{target, "service"})
		if err := s.UpdateConfig(cur); err != nil {
			return err
		}
	}
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 3600); err != nil {
		fmt.Println("  ✗ 没能设置出错后自动重启:", err)
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("启动服务: %w", err)
	}
	for i := 0; i < 50 && !serviceRunning(); i++ {
		time.Sleep(200 * time.Millisecond)
	}
	if !serviceRunning() {
		return fmt.Errorf("服务没有运行起来，见 %s", filepath.Join(state, "service.log"))
	}
	if hasConsoleParent() {
		printServiceInfo()
	}
	return nil
}

// hasConsoleParent is false in the elevated helper, whose window closes as
// soon as it is done; the process that started it prints the result.
func hasConsoleParent() bool { return len(os.Args) < 2 || os.Args[1] != "install-service" }

func stopService(s *mgr.Service) {
	s.Control(svc.Stop)
	for i := 0; i < 75; i++ {
		if st, err := s.Query(); err != nil || st.State == svc.Stopped {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// installExe copies the program. The old copy may still be mapped by a
// process that is just ending; a running program can be renamed, though.
func installExe(src, dst string) error {
	if a, err := os.Stat(src); err == nil {
		if b, err := os.Stat(dst); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	os.Remove(dst + ".old")
	if err := os.Rename(dst, dst+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	os.Remove(dst + ".old")
	return nil
}

// userProgram copies the program to where programs of a single user live,
// so autostart does not depend on the downloads folder.
func userProgram(exe string) (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_UserProgramFiles, windows.KF_FLAG_CREATE)
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "Remote")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "remote.exe")
	return dst, installExe(exe, dst)
}

// adminsOnly gives a directory to administrators and LocalSystem alone: it
// holds the device key and decides what the service does.
func adminsOnly(dir string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// allowSAS permits services to send Ctrl+Alt+Del, which Windows forbids by
// default. The previous value is kept for uninstall.
func allowSAS(state string) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, policyKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(policyValue)
	if err == nil && v&1 != 0 {
		return nil
	}
	saved := "unset"
	if err == nil {
		saved = fmt.Sprint(v)
	}
	if err := os.WriteFile(filepath.Join(state, "sas-policy"), []byte(saved), 0o600); err != nil {
		return err
	}
	return k.SetDWordValue(policyValue, uint32(v|1))
}

func restoreSAS(state string) {
	b, err := os.ReadFile(filepath.Join(state, "sas-policy"))
	if err != nil {
		return
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, policyKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	var v uint32
	if _, err := fmt.Sscan(string(b), &v); err == nil {
		k.SetDWordValue(policyValue, v)
	} else {
		k.DeleteValue(policyValue)
	}
	os.Remove(filepath.Join(state, "sas-policy"))
}

// ---- uninstall ----

func uninstallHostService() error {
	if !elevated() {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		fmt.Println("卸载服务需要管理员权限：请在弹出的确认框里点\"是\"。")
		code, err := runElevated(exe, "uninstall-service")
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return errNoAdmin
		}
		if err == nil && code != 0 {
			err = fmt.Errorf("卸载服务失败（退出码 %d）", code)
		}
		return err
	}
	return runUninstallService()
}

func runUninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	stopService(s)
	if err := s.Delete(); err != nil {
		return err
	}
	system("netsh.exe", "advfirewall", "firewall", "delete", "rule", "name="+firewallRuleName)
	dir, err := serviceDir()
	if err != nil {
		return err
	}
	restoreSAS(filepath.Join(dir, "host"))
	restoreWake(filepath.Join(dir, "host"))
	for i := 0; i < 10; i++ { // the worker may still be ending
		if err = os.Remove(filepath.Join(dir, "remote.exe")); err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	fmt.Printf("设备密钥和配对记录留在 %s，重新安装会继续使用；不要了可以删掉这个文件夹。\n", filepath.Join(dir, "host"))
	return nil
}

// ---- the service process ----

func runService() error {
	state, err := serviceStateDir()
	if err != nil {
		return err
	}
	logTo(filepath.Join(state, "service.log"))
	return svc.Run(serviceName, service{})
}

type service struct{}

func (service) Execute(_ []string, r <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); supervise(ctx) }()
	go sasLoop(ctx)
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 10_000}
				cancel()
				<-done
				return false, 0
			}
		case <-done:
			cancel()
			return true, 1
		}
	}
}

// systemEvent creates a named event that only LocalSystem can use.
func systemEvent(name string, manualReset bool) (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)")
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	var reset uint32
	if manualReset {
		reset = 1
	}
	h, err := windows.CreateEvent(&sa, reset, 0, n)
	if err != nil && h == 0 {
		return 0, err
	}
	return h, nil
}

// sasLoop presses Ctrl+Alt+Del whenever the worker asks for it.
func sasLoop(ctx context.Context) {
	sendSAS := windows.NewLazyDLL("sas.dll").NewProc("SendSAS")
	if dir, err := windows.GetSystemDirectory(); err == nil {
		sendSAS = windows.NewLazyDLL(filepath.Join(dir, "sas.dll")).NewProc("SendSAS")
	}
	if err := sendSAS.Find(); err != nil {
		log.Printf("service: no Ctrl+Alt+Del: %v", err)
		return // without the event the worker does not offer it
	}
	ev, err := systemEvent(host.SecureAttentionEvent, false)
	if err != nil {
		log.Printf("service: no Ctrl+Alt+Del: %v", err)
		return
	}
	defer windows.CloseHandle(ev)
	for ctx.Err() == nil {
		if r, _ := windows.WaitForSingleObject(ev, 1000); r == windows.WAIT_OBJECT_0 {
			log.Printf("service: Ctrl+Alt+Del")
			sendSAS.Call(0) // not as the user: as a service
		}
	}
}

// supervise keeps one worker running in the session on the screen, and
// moves it along when another user takes over the screen.
func supervise(ctx context.Context) {
	stop, err := systemEvent(stopEventName, true)
	if err != nil {
		log.Printf("service: %v", err)
		return
	}
	defer windows.CloseHandle(stop)
	const none = 0xFFFFFFFF
	backoff := time.Second
	for ctx.Err() == nil {
		session := windows.WTSGetActiveConsoleSessionId()
		if session == none {
			sleepCtx(ctx, 500*time.Millisecond) // between two sessions
			continue
		}
		windows.ResetEvent(stop)
		start := time.Now()
		w, err := startWorker(session)
		if err != nil {
			log.Printf("service: cannot start the host in session %d: %v", session, err)
			sleepCtx(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		log.Printf("service: host running in session %d (pid %d)", session, w.pid)
		for {
			if r, _ := windows.WaitForSingleObject(w.process, 500); r == windows.WAIT_OBJECT_0 {
				var code uint32
				windows.GetExitCodeProcess(w.process, &code)
				log.Printf("service: host ended (exit code %d)", code)
				if code == exitUpdated {
					// This process runs the old program. Ending without a
					// word makes Windows start the service again, with the
					// new one (see SetRecoveryActions).
					log.Print("service: updated, starting again")
					os.Exit(1)
				}
				if time.Since(start) > time.Minute {
					backoff = time.Second
				}
				sleepCtx(ctx, backoff)
				backoff = min(backoff*2, 30*time.Second)
				break
			}
			if ctx.Err() != nil || windows.WTSGetActiveConsoleSessionId() != session {
				windows.SetEvent(stop) // lets it release keys and say goodbye
				if r, _ := windows.WaitForSingleObject(w.process, 5000); r != windows.WAIT_OBJECT_0 {
					windows.TerminateProcess(w.process, 1)
				}
				break
			}
		}
		w.close()
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

type worker struct {
	process, job windows.Handle
	pid          uint32
}

func (w *worker) close() {
	windows.CloseHandle(w.process)
	if w.job != 0 {
		windows.CloseHandle(w.job) // ends whatever is left, such as ffmpeg
	}
}

// startWorker runs the host as LocalSystem in the given session: our own
// token, moved to that session.
func startWorker(session uint32) (*worker, error) {
	var own, token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return nil, err
	}
	defer own.Close()
	if err := windows.DuplicateTokenEx(own, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	if err := windows.SetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		return nil, fmt.Errorf("set session: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	app, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "service-worker"}))
	if err != nil {
		return nil, err
	}
	si := windows.StartupInfo{Flags: windows.STARTF_USESHOWWINDOW, ShowWindow: windows.SW_HIDE}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop, _ = windows.UTF16PtrFromString(`winsta0\default`)
	var pi windows.ProcessInformation
	const flags = windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED
	if err := windows.CreateProcessAsUser(token, app, cmdline, nil, nil, false, flags, nil, nil, &si, &pi); err != nil {
		return nil, err
	}
	defer windows.CloseHandle(pi.Thread)
	w := &worker{process: pi.Process, pid: pi.ProcessId}
	// Everything the worker starts ends with it, also if it crashes.
	if job, err := windows.CreateJobObject(nil, nil); err == nil {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		if err == nil {
			err = windows.AssignProcessToJobObject(job, pi.Process)
		}
		if err != nil {
			log.Printf("service: job object: %v", err)
			windows.CloseHandle(job)
		} else {
			w.job = job
		}
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		windows.TerminateProcess(pi.Process, 1)
		w.close()
		return nil, err
	}
	return w, nil
}

// ---- the worker process ----

func runServiceWorker(ctx context.Context) error {
	state, err := serviceStateDir()
	if err != nil {
		return err
	}
	logTo(filepath.Join(state, "remote.log"))
	b, err := os.ReadFile(filepath.Join(state, "args.json"))
	if err != nil {
		log.Print(err)
		return err
	}
	var args []string
	if err := json.Unmarshal(b, &args); err != nil {
		log.Print(err)
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	name, _ := windows.UTF16PtrFromString(stopEventName)
	if ev, err := windows.OpenEvent(windows.SYNCHRONIZE, false, name); err != nil {
		log.Printf("service: %v", err)
	} else {
		go func() {
			windows.WaitForSingleObject(ev, windows.INFINITE)
			cancel()
		}()
	}
	args = append(args, "-state="+state)
	return keepRunning(ctx, "host", func() error { return runHost(ctx, args) })
}
