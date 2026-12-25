package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/xyt10/remote/internal/ui"
)

// The start page: what a double click on the program opens. It joins the
// network, installs the host on this computer or opens the client, without
// a command line.

//go:embed startweb/index.html
var startPage []byte

const (
	hostAdmin = "127.0.0.1:47990"
	clientUI  = "127.0.0.1:47989"
)

type starter struct {
	ctx   context.Context
	token string
	use   pageUse

	mu sync.Mutex // one action at a time
}

// pageUse knows whether any page is still open: open pages ask for news every
// few seconds (every minute at worst, in the background), and a stream is
// one long request.
type pageUse struct {
	mu     sync.Mutex
	active int
	last   time.Time
}

func (u *pageUse) watch(h http.Handler) http.Handler {
	count := func(n int) {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.active += n
		u.last = time.Now()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count(1)
		defer count(-1)
		h.ServeHTTP(w, r)
	})
}

func (u *pageUse) waitIdle(ctx context.Context, d time.Duration) {
	start := time.Now()
	t := time.NewTicker(d / 20)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		u.mu.Lock()
		idle := u.active == 0 && time.Since(u.last) > d && time.Since(start) > d
		u.mu.Unlock()
		if idle {
			return
		}
	}
}

func runStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	open := fs.Bool("open", true, "自动打开窗口")
	browser := fs.Bool("browser", false, "在浏览器里打开，不用程序自己的窗口")
	idle := fs.Duration("idle", 0, "没有打开的页面多久以后自动退出（0：不退出）")
	addr := fs.String("ui", "127.0.0.1:0", "本地网页地址")
	logFile := fs.Bool("log", false, "把日志写到文件（没有终端时用）")
	fs.Parse(args)
	if *logFile {
		dir := defaultStateDir("start")
		os.MkdirAll(dir, 0o700)
		logTo(filepath.Join(dir, "remote.log"))
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	buf := make([]byte, 16)
	rand.Read(buf)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s := &starter{ctx: ctx, token: hex.EncodeToString(buf)}
	srv := &http.Server{Handler: s.use.watch(s.handler()), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	if *idle > 0 {
		go func() {
			s.use.waitIdle(ctx, *idle)
			stop()
		}()
	}
	url := "http://" + ln.Addr().String() + "/#" + s.token
	if *open {
		go func() {
			// Whoever closes the window is done; the client it opened ends
			// with it, an installed host does not.
			if openPage(ctx, url, *browser) {
				stop()
			}
		}()
	} else {
		fmt.Println("设置页：", url)
	}
	err = srv.Serve(ln)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *starter) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Write(startPage)
	})
	mux.Handle("GET /ui/", ui.Handler())
	api := func(path string, f func(r *http.Request) (any, error)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			// The token is in the page's URL fragment, so no other page and
			// no other user of this computer can call these.
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Remote-Token")), []byte(s.token)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			v, err := f(r)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				v = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(v)
		})
	}
	api("GET /api/state", func(r *http.Request) (any, error) { return s.state(r.Context()), nil })
	api("POST /api/join", func(r *http.Request) (any, error) {
		var c joinConfig
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(&c); err != nil {
			return nil, err
		}
		c.Control, c.AuthKey = normalizeControl(c.Control, c.AuthKey)
		if err := checkJoin(r.Context(), c); err != nil {
			return nil, err
		}
		if err := c.save(); err != nil {
			return nil, err
		}
		return s.state(r.Context()), nil
	})
	api("POST /api/host/install", func(r *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var opts struct {
			NoWake bool `json:"no_wake"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		c := loadJoinConfig()
		args := []string{"host", "-control", c.Control, "-authkey", c.AuthKey}
		if opts.NoWake {
			args = append(args, "-no-wake")
		}
		if err := runInstall(args); err != nil {
			return nil, err
		}
		for i := 0; i < 40 && !answers(r.Context(), hostAdmin); i++ {
			time.Sleep(250 * time.Millisecond)
		}
		return s.state(r.Context()), nil
	})
	api("POST /api/host/uninstall", func(r *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := runUninstall([]string{"host"}); err != nil {
			return nil, err
		}
		return s.state(r.Context()), nil
	})
	api("POST /api/client/open", func(r *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !answers(r.Context(), clientUI) {
			c := loadJoinConfig()
			var o clientOpts
			clientFlagSet(&o).Parse([]string{"-control", c.Control, "-authkey", c.AuthKey, "-ui", clientUI, "-open=false"})
			failed := make(chan error, 1)
			go func() { failed <- serveClient(s.ctx, &o, s.use.watch) }()
			for i := 0; !answers(r.Context(), clientUI); i++ {
				select {
				case err := <-failed:
					if err == nil {
						err = errors.New("客户端没有启动")
					}
					return nil, err
				case <-time.After(200 * time.Millisecond):
				}
				if i > 75 {
					return nil, errors.New("客户端没有启动")
				}
			}
		}
		return map[string]string{"url": "http://" + clientUI + "/"}, nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if ip := net.ParseIP(host); err != nil || host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "forbidden", http.StatusForbidden) // DNS rebinding
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

type startState struct {
	OS        string     `json:"os"`
	Name      string     `json:"name"`
	Joined    bool       `json:"joined"`
	Control   string     `json:"control"`
	Installed bool       `json:"installed"`
	Running   bool       `json:"running"`
	Admin     string     `json:"admin"`
	Host      *hostState `json:"host,omitempty"`
}

// hostState is what the host's admin page reports.
type hostState struct {
	Status  string `json:"status"`
	Pending []struct {
		Name string `json:"name"`
		PIN  string `json:"pin"`
	} `json:"pending"`
	Clients []struct {
		Name string `json:"name"`
	} `json:"clients"`
}

func (s *starter) state(ctx context.Context) startState {
	c := loadJoinConfig()
	name, _ := os.Hostname()
	st := startState{OS: runtime.GOOS, Name: name, Joined: c.Control != "" && c.AuthKey != "", Control: c.Control,
		Installed: autostartInstalled("host"), Admin: "http://" + hostAdmin + "/"}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, st.Admin+"api/state", nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		defer resp.Body.Close()
		var h hostState
		if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&h) == nil {
			st.Running, st.Host = true, &h
		}
	}
	return st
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
