// Command remote is a self hosted remote desktop built from three parts,
// following the Tailscale + Sunshine + Moonlight recipe:
//
//	remote coord   coordination server: node registry, NAT traversal, relay
//	remote host    on the machine to be controlled: capture, encode, stream
//	remote client  on the machine you sit at: view and control in a window
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/xyt10/remote/internal/app"
	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/update"
)

var version = "dev"

const usage = `remote %s — 自托管远程桌面（组网 + 串流 + 客户端）

用法（双击程序，或者用 remote start，在窗口里就能完成全部操作）:
  remote start            打开窗口：加入网络、安装主机、连接别的电脑
  remote coord  [flags]   运行协调服务器（放在一台有公网 IP 的机器上，类似 Tailscale 控制面 + DERP 中继）
  remote host   [flags]   在被控电脑上运行：抓屏、编码、串流、注入键鼠（类似 Sunshine）
  remote client [flags]   在你手边的电脑上运行：打开窗口，看画面、操作（类似 Moonlight）
  remote peers  [flags]   列出网络里的设备和连接路径
  remote wake 主机名      远程开机：唤醒一台睡眠或关机的主机（Wake-on-LAN）
  remote setup            在被控电脑上运行一次：准备内置的 ffmpeg、安装需要的驱动（手柄、声音、键鼠权限）
  remote install host|client [flags]   设为自动运行（Windows 主机装成系统服务，开机即可用；参数同上）
  remote uninstall host|client         取消自动运行
  remote update           更新到最新版：下载、核对、替换这个程序和后台的主机（加 -check 只看有没有）
  remote licenses         内置第三方程序的许可证和源码地址
  remote version

每个子命令加 -h 查看参数。公共参数也可以用环境变量 REMOTE_CONTROL、REMOTE_AUTHKEY 提供。
`

func main() {
	os.Setenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING", "true")
	log.SetFlags(log.Ltime)
	if len(os.Args) < 2 {
		os.Args = append(os.Args, clickArgs()...)
	}
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "start":
		err = runStart(ctx, os.Args[2:])
	case "coord":
		err = runCoord(ctx, os.Args[2:])
	case "host":
		err = runHost(ctx, os.Args[2:])
	case "client":
		err = runClient(ctx, os.Args[2:])
	case "peers":
		err = runPeers(ctx, os.Args[2:])
	case "wake":
		err = runWake(ctx, os.Args[2:])
	case "install":
		err = runInstall(os.Args[2:])
	case "uninstall":
		err = runUninstall(os.Args[2:])
	case "autostart":
		err = runAutostart(ctx, os.Args[2:])
	case "restart-task": // Windows, see again_windows.go
		err = runRestartTask(os.Args[2:])
	case "update":
		err = runUpdate(ctx, os.Args[2:])
	// The Windows service (service_windows.go); not for typing by hand.
	case "install-service":
		err = runInstallService(os.Args[2:])
	case "uninstall-service":
		err = runUninstallService()
	case "service":
		err = runService()
	case "check-permissions": // macOS, see permissions_darwin.go
		os.Exit(checkPermissions())
	// The sign-in screen of a Mac (login_darwin.go).
	case "install-login":
		err = runInstallLogin(os.Args[2:])
	case "uninstall-login":
		err = runUninstallLogin()
	case "login-host":
		err = runLoginHost(ctx)
	case "service-worker":
		err = runServiceWorker(ctx)
	case "setup":
		err = runSetup(os.Args[2:])
	case "licenses":
		err = runLicenses()
	case "version", "-v", "--version":
		fmt.Println(version)
		fmt.Print(bundledSummary())
	case "help", "-h", "--help":
		fmt.Fprintf(os.Stdout, usage, version)
	default:
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if errors.Is(err, errUpdated) {
		log.Print("update: starting the new version")
		err = startAgain()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func defaultStateDir(role string) string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "remote", role)
}

type nodeFlags struct {
	control, authKey, name, state string
	port                          int
	forceRelay                    bool
	loss                          float64
}

func (n *nodeFlags) register(fs *flag.FlagSet, role string, port int) {
	hn, _ := os.Hostname()
	control, authKey := joinDefaults()
	fs.StringVar(&n.control, "control", control, "协调服务器地址，如 http://1.2.3.4:7470，或协调服务器显示的加入码（或 $REMOTE_CONTROL）")
	fs.StringVar(&n.authKey, "authkey", authKey, "加入网络用的密钥，加入码里已经有（或 $REMOTE_AUTHKEY）")
	fs.StringVar(&n.name, "name", hn, "本设备在网络里的名字")
	fs.StringVar(&n.state, "state", defaultStateDir(role), "状态目录（设备密钥、配对记录）")
	fs.IntVar(&n.port, "port", port, "本地 UDP 端口（0 = 随机）")
	fs.BoolVar(&n.forceRelay, "force-relay", false, "调试：不打洞，只走中继")
	fs.Float64Var(&n.loss, "debug-loss", 0, "调试：随机丢弃这个比例的收到的包（如 0.03）")
}

func (n *nodeFlags) start(ctx context.Context, isHost bool) (*mesh.Node, error) {
	n.control, n.authKey = normalizeControl(n.control, n.authKey)
	if n.control == "" || n.authKey == "" {
		return nil, errors.New("需要 -control 和 -authkey（协调服务器启动时会打印）")
	}
	return mesh.Start(ctx, mesh.Config{
		ControlURL: n.control, AuthKey: n.authKey, Name: n.name, StateDir: n.state,
		Port: n.port, Host: isHost, ForceRelay: n.forceRelay, DebugLoss: n.loss, Logf: log.Printf,
	})
}

func runCoord(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("coord", flag.ExitOnError)
	listen := fs.String("listen", ":7470", "监听地址（TCP: API+中继，UDP: 地址发现，同一端口号）")
	authKey := fs.String("authkey", os.Getenv("REMOTE_AUTHKEY"), "设备加入网络需要的密钥（留空则自动生成并保存）")
	state := fs.String("state", defaultStateDir("coord"), "状态目录")
	cert := fs.String("tls-cert", "", "TLS 证书（推荐在公网使用）")
	keyFile := fs.String("tls-key", "", "TLS 私钥")
	fs.Parse(args)
	if err := os.MkdirAll(*state, 0o700); err != nil {
		return err
	}
	if *authKey == "" {
		p := filepath.Join(*state, "authkey")
		if b, err := os.ReadFile(p); err == nil {
			*authKey = strings.TrimSpace(string(b))
		} else {
			buf := make([]byte, 16)
			rand.Read(buf)
			*authKey = hex.EncodeToString(buf)
			if err := os.WriteFile(p, []byte(*authKey+"\n"), 0o600); err != nil {
				return err
			}
		}
	}
	srv := coord.NewServer(*authKey, filepath.Join(*state, "nodes.json"))
	if err := srv.Load(); err != nil {
		return err
	}
	scheme := "http"
	if *cert != "" {
		scheme = "https"
	}
	log.Printf("coord: 加入码（在每台设备上双击 remote，填进去；它等于进入网络的钥匙，别公开）：")
	log.Printf("coord:     %s://<这台机器的 IP 或域名>%s#%s", scheme, portOf(*listen), *authKey)
	for _, ip := range lanAddrs() {
		log.Printf("coord:     局域网内： %s://%s%s#%s", scheme, ip, portOf(*listen), *authKey)
	}
	log.Printf("coord: 或者用命令行： remote host -control %s://<IP>%s -authkey %s", scheme, portOf(*listen), *authKey)
	return srv.ListenAndServe(ctx, *listen, *cert, *keyFile)
}

// lanAddrs lists this machine's private IPv4 addresses.
func lanAddrs() (out []string) {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

func portOf(listen string) string {
	_, p, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	return ":" + p
}

type hostOpts struct {
	nf                                     nodeFlags
	ffmpeg, capture, encoder, audio, admin string
	pointer, filesDir, awake               string
	gop                                    time.Duration
	fec                                    int
	noInput, noClipboard, noFiles          bool
	signIn                                 bool // on the sign-in screen of a Mac
	busy                                   *atomic.Pointer[host.Host]
}

func hostFlagSet(o *hostOpts) *flag.FlagSet {
	fs := flag.NewFlagSet("host", flag.ExitOnError)
	o.nf.register(fs, "host", 41641)
	fs.StringVar(&o.ffmpeg, "ffmpeg", "auto", "ffmpeg 可执行文件；auto = 用内置的，没有时用 PATH 里的")
	fs.StringVar(&o.capture, "capture", "auto", "画面来源：auto（本机主屏幕）、test（测试图案）或自定义 ffmpeg 输入参数，可用 {fps}")
	fs.StringVar(&o.encoder, "encoder", "auto", "编码器：auto（自动检测显卡，支持的话还有 HEVC 和 AV1），或 libx264、h264_nvenc、h264_qsv、h264_amf、h264_vaapi、h264_videotoolbox；每种编码一个，用逗号隔开，比如 h264_nvenc,hevc_nvenc,av1_nvenc")
	fs.DurationVar(&o.gop, "gop", 4*time.Second, "关键帧间隔（丢包时另会按需重启编码器拿关键帧）")
	fs.StringVar(&o.audio, "audio", "auto", "声音来源：auto、off、test 或自定义 ffmpeg 输入参数")
	fs.IntVar(&o.fec, "fec", 20, "前向纠错冗余百分比")
	fs.StringVar(&o.admin, "admin", "127.0.0.1:47990", "本地管理页地址（显示配对 PIN），空 = 关闭")
	fs.BoolVar(&o.noInput, "no-input", false, "只看不控：不注入键鼠")
	fs.BoolVar(&o.noClipboard, "no-clipboard", false, "关闭剪贴板同步")
	fs.BoolVar(&o.noFiles, "no-files", false, "关闭文件传输（浏览/下载主机文件、上传文件到主机）")
	fs.StringVar(&o.filesDir, "files-dir", "", "上传的文件存到哪里（默认：用户的“下载”文件夹）")
	fs.StringVar(&o.awake, "awake", host.AwakeStream, "防休眠：stream（有人在看时不休眠、不关屏）、always（接电源时一直不休眠，随时能连上）、off")
	fs.StringVar(&o.pointer, "pointer-region", "screen", "Windows：绝对鼠标坐标对应 screen（主屏幕，默认抓的就是它）或 desktop（自定义抓整个虚拟桌面时）")
	return fs
}

type clientOpts struct {
	nf          nodeFlags
	ui, connect string
	open        bool
	browser     bool
}

func clientFlagSet(o *clientOpts) *flag.FlagSet {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	o.nf.register(fs, "client", 0)
	fs.BoolVar(&o.browser, "browser", false, "不用程序自己的窗口，改在浏览器里用")
	fs.StringVar(&o.ui, "ui", "127.0.0.1:47989", "-browser 时的本地网页地址")
	fs.BoolVar(&o.open, "open", true, "-browser 时自动打开浏览器")
	fs.StringVar(&o.connect, "connect", "", "打开后直接连接这台主机")
	return fs
}

// flagSetFor returns a role's flags (used to validate `remote install`).
func flagSetFor(role string) *flag.FlagSet {
	if role == "host" {
		fs := hostFlagSet(&hostOpts{})
		fs.Init("host", flag.ContinueOnError)
		return fs
	}
	fs := clientFlagSet(&clientOpts{})
	fs.Init("client", flag.ContinueOnError)
	return fs
}

func runHost(ctx context.Context, args []string) error {
	var o hostOpts
	hostFlagSet(&o).Parse(args)
	switch o.awake {
	case host.AwakeStream, host.AwakeAlways, host.AwakeOff:
	default:
		return fmt.Errorf("-awake 只能是 stream、always 或 off，不能是 %q", o.awake)
	}

	askPermissions(ctx, !o.noInput)
	return serveInTurn(ctx, &o)
}

// serveHost runs the host until ctx ends.
func serveHost(ctx context.Context, o *hostOpts) error {
	nf := &o.nf
	node, err := nf.start(ctx, true)
	if err != nil {
		return err
	}
	defer node.Close()
	update.Clean()
	if !o.signIn { // for the sign-in screen's host, see followVersion
		os.WriteFile(filepath.Join(nf.state, versionFile), []byte(version), 0o600)
	}
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	h, err := host.New(node, host.Config{
		StateDir:      nf.state,
		FFmpeg:        host.FFmpegConfig{Path: o.ffmpeg, Capture: o.capture, Encoder: o.encoder, GOP: o.gop},
		Audio:         o.audio,
		FECPercent:    o.fec,
		NoInput:       o.noInput,
		NoClipboard:   o.noClipboard,
		NoFiles:       o.noFiles,
		FilesDir:      o.filesDir,
		PointerRegion: o.pointer,
		Awake:         o.awake,
		ShowPIN:       !o.signIn,
		SignIn:        o.signIn,
		Logf:          log.Printf,
		Version:       version,
		Update:        updateSelf,
		Updated:       func() { end(errUpdated) },
	})
	if err != nil {
		return err
	}
	if o.busy != nil {
		o.busy.Store(h)
		defer o.busy.Store(nil)
	}
	if o.admin != "" {
		ln, err := net.Listen("tcp", o.admin)
		if err != nil {
			log.Printf("host: admin page disabled: %v", err)
		} else {
			defer ln.Close()
			log.Printf("host: 管理页 http://%s （配对 PIN 也会显示在这里）", ln.Addr())
			go (&http.Server{Handler: h.AdminHandler(), ReadHeaderTimeout: 10 * time.Second}).Serve(ln)
		}
	}
	err = h.Serve(ctx)
	if errors.Is(context.Cause(ctx), errUpdated) {
		return errUpdated
	}
	return err
}

// versionFile in the host's state directory says which version ran last.
const versionFile = "version"

func runClient(ctx context.Context, args []string) error {
	var o clientOpts
	clientFlagSet(&o).Parse(args)
	if app.Available && !o.browser && o.open && os.Args[1] != "autostart" {
		o.nf.control, o.nf.authKey = normalizeControl(o.nf.control, o.nf.authKey)
		c := &computer{nf: o.nf}
		c.fixed.Store(o.nf.control != "" && o.nf.authKey != "")
		return showApp(ctx, c, o.connect)
	}
	return serveClient(ctx, &o)
}

// serveClient runs the client as a page for a browser on this computer.
func serveClient(ctx context.Context, o *clientOpts) error {
	node, err := o.nf.start(ctx, false)
	if err != nil {
		return err
	}
	defer node.Close()
	ln, err := net.Listen("tcp", o.ui)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: client.New(node, log.Printf).Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	url := "http://" + ln.Addr().String() + "/"
	if o.connect != "" {
		url += "?connect=" + o.connect
	}
	log.Printf("client: 打开 %s", url)
	if o.open {
		go func() {
			node.WaitNetMap(ctx)
			openBrowser(url)
		}()
	}
	err = srv.Serve(ln)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// runPeers lists the network. It only reads from the coordinator (it does
// not join the network, so it cannot disturb a client or host running on
// this machine) and, if a local client is running, adds its path to each
// peer.
func runPeers(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("peers", flag.ExitOnError)
	defControl, defKey := joinDefaults()
	control := fs.String("control", defControl, "协调服务器地址或加入码（或 $REMOTE_CONTROL）")
	authKey := fs.String("authkey", defKey, "加入网络用的密钥（或 $REMOTE_AUTHKEY）")
	ui := fs.String("ui", "127.0.0.1:47989", "本机客户端的网页地址（在运行时显示连接路径）")
	fs.Parse(args)
	*control, *authKey = normalizeControl(*control, *authKey)
	if *control == "" || *authKey == "" {
		return errors.New("需要 -control 和 -authkey（协调服务器启动时会打印）")
	}
	nodes, err := listNodes(ctx, *control, *authKey)
	if err != nil {
		return err
	}
	paths := localPaths(ctx, *ui)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "NAME\tIP\tOS\tROLE\tSTATUS\tPATH\tENDPOINTS\n")
	for _, p := range nodes {
		role, status, path := "client", "离线", "-"
		if p.Host {
			role = "host"
		}
		if p.Online {
			status = "在线"
		}
		if pi, ok := paths[p.Key]; ok {
			path = pi
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.IP, p.OS, role, status, path, strings.Join(p.Endpoints, " "))
	}
	return tw.Flush()
}

// listNodes asks the coordinator for every node.
func listNodes(ctx context.Context, control, authKey string) ([]coord.Node, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(control, "/")+"/api/nodes", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+authKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("coordinator: %s", resp.Status)
	}
	var nodes []coord.Node
	return nodes, json.NewDecoder(resp.Body).Decode(&nodes)
}

// localPaths asks a client running on this machine how it reaches each peer.
func localPaths(ctx context.Context, ui string) map[key.Public]string {
	out := map[key.Public]string{}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ui+"/api/peers", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	var data struct {
		Self  coord.Node `json:"self"`
		Peers []struct {
			Key  key.Public    `json:"key"`
			Path mesh.PathInfo `json:"path"`
		} `json:"peers"`
	}
	if json.NewDecoder(resp.Body).Decode(&data) != nil {
		return out
	}
	out[data.Self.Key] = "本机"
	for _, p := range data.Peers {
		if p.Path.Direct {
			out[p.Key] = fmt.Sprintf("直连 %s %v", p.Path.Endpoint, p.Path.Latency.Round(time.Millisecond))
		} else {
			out[p.Key] = "中继"
		}
	}
	return out
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Start()
}
