package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xyt10/remote/internal/app"
	"github.com/xyt10/remote/internal/bundle"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/update"
)

// The window: what a double click on the program opens. It joins the
// network, sets up the host on this computer and shows other computers,
// without a command line.

const hostAdmin = "127.0.0.1:47990"

func runStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	logFile := fs.Bool("log", false, "把日志写到文件（没有终端时用）")
	connect := fs.String("connect", "", "打开后直接连接这台主机")
	fs.Parse(args)
	if *logFile {
		dir := defaultStateDir("start")
		os.MkdirAll(dir, 0o700)
		logTo(filepath.Join(dir, "remote.log"))
	}
	hn, _ := os.Hostname()
	err := showApp(ctx, &computer{nf: nodeFlags{name: hn, state: defaultStateDir("client")}}, *connect)
	if errors.Is(err, errUpdated) {
		return err
	}
	if err != nil && *logFile {
		tell("Remote 打不开窗口：" + err.Error())
	}
	return err
}

func showApp(ctx context.Context, c *computer, connect string) error {
	if !app.Available {
		return errors.New("这个版本没有窗口。请用名字带 desktop 的版本，或者用命令行：remote install host 让这台电脑能被控制，remote client -browser 在浏览器里控制别的电脑")
	}
	update.Clean()
	err := app.Run(app.Options{Computer: c, Dir: c.nf.state, Host: connect, Version: version, Logf: log.Printf, Close: ctx.Done(), OpenURL: openBrowser,
		FFmpeg: func() string {
			if p, err := bundle.Path(bundle.FFmpeg); err == nil && p != "" {
				return p
			}
			p, _ := exec.LookPath("ffmpeg")
			return p
		}})
	if err == nil && c.updated.Load() {
		return errUpdated
	}
	return err
}

// computer is this computer, for the window.
type computer struct {
	nf    nodeFlags
	fixed atomic.Bool // control and authKey in nf were given on the command line

	updated atomic.Bool // the program is to start again
}

func (c *computer) join() joinConfig {
	if c.fixed.Load() {
		return joinConfig{Control: c.nf.control, AuthKey: c.nf.authKey}
	}
	var j joinConfig
	j.Control, j.AuthKey = joinDefaults()
	return j
}

func (c *computer) State(ctx context.Context) app.State {
	j := c.join()
	name, _ := os.Hostname()
	st := app.State{Name: name, Joined: j.Control != "" && j.AuthKey != "", Control: j.Control, Installed: autostartInstalled("host")}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hostAdmin+"/api/state", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return st
	}
	defer resp.Body.Close()
	// What the host's local interface reports.
	var h struct {
		Status  string              `json:"status"`
		Pending []host.PendingPIN   `json:"pending"`
		Clients []host.PairedClient `json:"clients"`

		Password bool   `json:"password"`
		Version  string `json:"version"`
		Self     struct {
			Key string `json:"key"`
		} `json:"self"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&h) != nil {
		return st
	}
	st.Running, st.Status, st.Password, st.Version, st.Key = true, host.StatusText(h.Status), h.Password, h.Version, h.Self.Key
	for _, p := range h.Pending {
		st.Pending = append(st.Pending, app.Pending{Name: p.Name, PIN: p.PIN})
	}
	for _, p := range h.Clients {
		st.Clients = append(st.Clients, app.Paired{Name: p.Name, Key: p.Key.String(), Since: p.PairedAt})
	}
	return st
}

func (c *computer) Join(ctx context.Context, code string) error {
	var j joinConfig
	j.Control, j.AuthKey = normalizeControl(code, "")
	if err := checkJoin(ctx, j); err != nil {
		return err
	}
	c.fixed.Store(false)
	return j.save()
}

func (c *computer) InstallHost(ctx context.Context, wake bool) error {
	j := c.join()
	args := []string{"host", "-control", j.Control, "-authkey", j.AuthKey}
	if !wake {
		args = append(args, "-no-wake")
	}
	if err := runInstall(args); err != nil {
		return err
	}
	for i := 0; i < 40 && !answers(ctx, hostAdmin); i++ {
		time.Sleep(250 * time.Millisecond)
	}
	return nil
}

func (c *computer) UninstallHost(context.Context) error { return runUninstall([]string{"host"}) }

func (c *computer) Unpair(ctx context.Context, client string) error {
	return tellHost(ctx, "/unpair", url.Values{"key": {client}})
}

func (c *computer) SetPassword(ctx context.Context, password string) error {
	return tellHost(ctx, "/password", url.Values{"password": {password}})
}

func (c *computer) Update(ctx context.Context, say func(done, total int64)) error {
	_, err := updateThis(ctx, say)
	if err == nil {
		c.updated.Store(true)
	}
	return err
}

// tellHost uses the local interface of the host on this computer.
func tellHost(ctx context.Context, path string, v url.Values) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+hostAdmin+path, strings.NewReader(v.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	return errors.New(strings.TrimSpace(string(b)))
}

func (c *computer) Connect(ctx context.Context) (*mesh.Node, error) {
	nf, j := c.nf, c.join()
	nf.control, nf.authKey = j.Control, j.AuthKey
	return nf.start(ctx, false)
}

// answers tells whether something of ours listens on a local address.
func answers(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: 300 * time.Millisecond}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// checkJoin tries the address and the key.
func checkJoin(ctx context.Context, c joinConfig) error {
	if c.Control == "" {
		return errors.New("请填写加入码，或者服务器地址和密钥")
	}
	if c.AuthKey == "" {
		return errors.New("还缺密钥：加入码的样子是 http://地址:7470#密钥")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Control+"/api/nodes", nil)
	if err != nil {
		return errors.New("地址写得不对：" + c.Control)
	}
	req.Header.Set("Authorization", "Bearer "+c.AuthKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("连不上服务器 %s：请检查地址，以及服务器有没有在运行、端口有没有放行（%w）", c.Control, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK && strings.Contains(resp.Header.Get("Content-Type"), "json"):
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errors.New("密钥不对")
	}
	return fmt.Errorf("%s 不是 Remote 的协调服务器（%s）", c.Control, resp.Status)
}

// autostartInstalled tells whether `remote install <role>` was done.
func autostartInstalled(role string) bool {
	switch runtime.GOOS {
	case "windows":
		return role == "host" && serviceExists() ||
			exec.Command("schtasks", "/Query", "/TN", taskName(role)).Run() == nil
	case "darwin":
		_, err := os.Stat(launchAgentPath(role))
		return err == nil
	case "linux":
		_, err := os.Stat(systemdUnitPath(role))
		return err == nil
	}
	return false
}
