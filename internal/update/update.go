// Package update replaces this program by the newest release.
//
// A release is taken from one place only, over HTTPS, and has to match the
// checksum published with it. Whoever asks for an update can neither choose
// the version nor supply another program: so a host may let its paired
// clients ask, and a host with the rights of the system any local program.
package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Site has the releases. Tests build programs that look elsewhere.
var Site = "https://github.com/xyt10/remote/releases"

// ErrCurrent means that there is nothing newer.
var ErrCurrent = errors.New("已经是最新版")

// Progress is told how much there is of how much.
type Progress func(done, total int64)

const maxSize = 1 << 30

// stall is how long a download may stand still.
var stall = 45 * time.Second

// The program as it was started: once it is replaced, the system may name
// another file.
var self, selfErr = locate()

func locate() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe, nil
}

// Program is the path of this program's file.
func Program() string { return self }

// target is what an update replaces: the file, or on macOS the bundle that
// it is in.
func target() (string, error) {
	if selfErr != nil {
		return "", selfErr
	}
	if strings.Contains(self, "/AppTranslocation/") {
		return "", errors.New("macOS 正在一个临时的位置运行它：请先把 Remote 拖进「应用程序」文件夹，从那里打开再更新")
	}
	return bundleOf(self), nil
}

// bundleOf is the application that a program is in, or else the program.
func bundleOf(exe string) string {
	if app, ok := strings.CutSuffix(exe, ".app/Contents/MacOS/remote"); ok && runtime.GOOS == "darwin" {
		return app + ".app"
	}
	return exe
}

// Newer compares versions such as v0.10.2; ours may be a development build.
func Newer(theirs, ours string) bool {
	num := func(s string) (n [3]int) {
		fmt.Sscanf(strings.TrimPrefix(s, "v"), "%d.%d.%d", &n[0], &n[1], &n[2])
		return n
	}
	t, o := num(theirs), num(ours)
	return slices.Compare(t[:], o[:]) > 0
}

// file is the name of this program in a release.
func file(goos, goarch string, window bool) string {
	switch goos {
	case "windows":
		return "remote-windows-" + goarch + ".exe"
	case "darwin":
		if goarch == "arm64" {
			return "Remote-mac-apple-silicon.zip"
		}
		return "Remote-mac-intel.zip"
	}
	name := "remote-" + goos + "-" + goarch
	if window {
		name += "-desktop"
	}
	return name
}

func transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = proxy
	t.ResponseHeaderTimeout = 30 * time.Second
	return t
}

var versionTag = regexp.MustCompile(`/tag/v(\d+\.\d+\.\d+)$`)

// Latest asks for the version of the newest release.
func Latest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, Site+"/latest", nil)
	if err != nil {
		return "", err
	}
	tr := transport()
	defer tr.CloseIdleConnections()
	// The address it leads to names the version.
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("连不上 GitHub：%w", err)
	}
	resp.Body.Close()
	m := versionTag.FindStringSubmatch(resp.Header.Get("Location"))
	if m == nil {
		return "", fmt.Errorf("没有找到发布的版本（%s）", resp.Status)
	}
	return m[1], nil
}

// get opens a file of a release. Reading it fails if it stands still.
func get(ctx context.Context, version, name string) (io.ReadCloser, int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, Site+"/download/v"+version+"/"+name, nil)
	if err != nil {
		cancel(nil)
		return nil, 0, err
	}
	tr := transport()
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		cancel(nil)
		return nil, 0, fmt.Errorf("连不上 GitHub：%w", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel(nil)
		return nil, 0, fmt.Errorf("下载 %s：%s", name, resp.Status)
	}
	b := &body{ReadCloser: resp.Body, ctx: ctx}
	b.timer = time.AfterFunc(stall, func() { cancel(errors.New("下载停住了，请检查网络后再试")) })
	b.done = func() { b.timer.Stop(); cancel(nil); tr.CloseIdleConnections() }
	return b, resp.ContentLength, nil
}

type body struct {
	io.ReadCloser
	ctx   context.Context
	timer *time.Timer
	done  func()
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && b.ctx.Err() != nil {
		err = context.Cause(b.ctx)
	} else if err == nil {
		b.timer.Reset(stall)
	}
	return n, err
}

func (b *body) Close() error {
	defer b.done()
	return b.ReadCloser.Close()
}

// sum is the published checksum of a file.
func sum(ctx context.Context, version, name string) (string, error) {
	r, _, err := get(ctx, version, "SHA256SUMS.txt")
	if err != nil {
		return "", err
	}
	defer r.Close()
	sc := bufio.NewScanner(io.LimitReader(r, 1<<20))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("版本 %s 里没有 %s", version, name)
}

// A Download is a file of a release that has the right checksum.
type Download struct {
	Version string
	Path    string
	target  string
}

// Remove deletes the file.
func (d *Download) Remove() { os.Remove(d.Path) }

// Fetch gets what replaces this program (window: the kind that has one) and
// puts it next to it. A copy that somebody has already is used instead of
// downloading; it has to have the same published checksum.
func Fetch(ctx context.Context, version string, window bool, copy io.Reader, p Progress) (*Download, error) {
	t, err := target()
	if err != nil {
		return nil, err
	}
	return fetch(ctx, version, file(runtime.GOOS, runtime.GOARCH, window), t, copy, p)
}

func fetch(ctx context.Context, version, name, target string, src io.Reader, p Progress) (d *Download, err error) {
	// First of all, whether the program can be replaced at all.
	out, err := os.CreateTemp(filepath.Dir(target), ".remote-update-*")
	if err != nil {
		return nil, fmt.Errorf("不能改 %s 里的程序：%w", filepath.Dir(target), err)
	}
	defer func() {
		out.Close()
		if err != nil {
			os.Remove(out.Name())
		}
	}()
	want, err := sum(ctx, version, name)
	if err != nil {
		return nil, err
	}
	total := int64(-1)
	if src == nil {
		r, n, err := get(ctx, version, name)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		src, total = r, n
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h, &counter{p: p, total: total}), io.LimitReader(src, maxSize))
	if err != nil {
		return nil, fmt.Errorf("下载 %s：%w", name, err)
	}
	if total >= 0 && n != total {
		return nil, fmt.Errorf("下载 %s：只收到一部分", name)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return nil, fmt.Errorf("%s 和发布的校验值对不上，没有安装", name)
	}
	if err := out.Close(); err != nil {
		return nil, err
	}
	return &Download{Version: version, Path: out.Name(), target: target}, nil
}

type counter struct {
	p           Progress
	done, total int64
	last        time.Time
}

func (c *counter) Write(b []byte) (int, error) {
	c.done += int64(len(b))
	if now := time.Now(); c.p != nil && (c.done == c.total || now.Sub(c.last) > 150*time.Millisecond) {
		c.last = now
		c.p(c.done, c.total)
	}
	return len(b), nil
}

// Install puts the download in place of this program, once it has shown that
// it runs here. The running program is not affected; start it again.
func (d *Download) Install(ctx context.Context) error {
	fresh, cleanup, err := unpack(ctx, d.Path, d.target)
	if err != nil {
		return err
	}
	defer cleanup()
	exe := fresh
	if strings.HasSuffix(fresh, ".app") {
		exe = filepath.Join(fresh, "Contents", "MacOS", "remote")
	}
	if err := runs(ctx, exe, d.Version); err != nil {
		return err
	}
	return swap(fresh, d.target)
}

// runs has the new program tell its version.
func runs(ctx context.Context, exe, version string) error {
	if err := os.Chmod(exe, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "version")
	quiet(cmd)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("新版本在这台电脑上运行不了，没有安装：%w", err)
	}
	if first, _, _ := bytes.Cut(out, []byte("\n")); strings.TrimSpace(string(first)) != version {
		return fmt.Errorf("新版本自称是 %q，应该是 %s，没有安装", first, version)
	}
	return nil
}

// swap puts fresh where old is. A running program can be renamed on every
// system, but on Windows neither replaced nor deleted.
func swap(fresh, target string) error {
	away := ""
	for i := range 20 {
		p := fmt.Sprintf("%s.old%d", target, i)
		os.RemoveAll(p)
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			away = p
			break
		}
	}
	if away == "" {
		return errors.New("旧版本的文件还被占用着，请重启电脑后再更新")
	}
	if err := os.Rename(target, away); err != nil {
		return err
	}
	if err := os.Rename(fresh, target); err != nil {
		return errors.Join(err, os.Rename(away, target))
	}
	os.RemoveAll(away) // or Clean does, later
	return nil
}

// Clean deletes what an update could not delete while it was in use.
func Clean() {
	t, err := target()
	if err != nil {
		return
	}
	old, _ := filepath.Glob(quoteGlob(t) + ".old[0-9]*")
	for _, p := range old {
		os.RemoveAll(p)
	}
}

func quoteGlob(s string) string {
	if runtime.GOOS == "windows" { // where Glob knows no quotes
		if strings.ContainsAny(s, "*?[") {
			return "\x00"
		}
		return s
	}
	return regexp.MustCompile(`[\\*?\[]`).ReplaceAllString(s, `\$0`)
}
