package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/app"
	"github.com/xyt10/remote/internal/update"
)

// errUpdated ends a program that has been replaced: startAgain runs the new
// one.
var errUpdated = errors.New("updated")

// updateSelf replaces this program by the newest release: what a host does
// when it is asked to.
func updateSelf(ctx context.Context, program io.Reader, say func(done, total int64)) (string, error) {
	v, err := update.Latest(ctx)
	if err != nil {
		return "", err
	}
	if !update.Newer(v, version) {
		return "", update.ErrCurrent
	}
	d, err := update.Fetch(ctx, v, app.Available, program, say)
	if err != nil {
		return "", err
	}
	defer d.Remove()
	return v, d.Install(ctx)
}

// updateThis updates this computer: the program and the host that runs in
// the background, which may be another copy with other rights.
func updateThis(ctx context.Context, say func(done, total int64)) (string, error) {
	v, err := update.Latest(ctx)
	if err != nil {
		return "", err
	}
	hv, running := hostVersion(ctx)
	hostToo := running && update.Newer(v, hv)
	if !update.Newer(v, version) && !hostToo {
		return "", update.ErrCurrent
	}
	d, err := update.Fetch(ctx, v, app.Available, nil, say)
	if err != nil {
		return "", err
	}
	defer d.Remove()
	if hostToo {
		if err := updateHost(ctx, d.Path); err != nil {
			// The window offers to install it again.
			log.Printf("update: the host in the background: %v", err)
		}
	}
	return v, d.Install(ctx)
}

// hostVersion asks the host on this computer. Before 0.4.0 it did not say.
func hostVersion(ctx context.Context) (v string, running bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hostAdmin+"/api/state", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var h struct {
		Version string `json:"version"`
	}
	return h.Version, resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&h) == nil
}

// updateHost has the host on this computer update itself. It gets our copy,
// which it checks; if that is not what it needs, it downloads its own.
func updateHost(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = askHost(ctx, f); err != nil && !errors.Is(err, errOldHost) {
		log.Printf("update: the host does not take our copy: %v", err)
		err = askHost(ctx, nil)
	}
	return err
}

var errOldHost = errors.New("后台的主机版本太旧，不会自己更新，请重新安装")

func askHost(ctx context.Context, program io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+hostAdmin+"/update", program)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(b)))
	}
	var res struct {
		Updated string `json:"updated"`
	}
	if json.Unmarshal(b, &res) != nil || res.Updated == "" {
		return errOldHost // answers everything with its page
	}
	return nil
}

func runUpdate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	check := fs.Bool("check", false, "只看有没有新版本，不更新")
	fs.Parse(args)
	if *check {
		v, err := update.Latest(ctx)
		if err == nil && update.Newer(v, version) {
			fmt.Printf("有新版本 %s（现在是 %s），运行 remote update 更新\n", v, version)
		} else if err == nil {
			fmt.Printf("%s %s\n", update.ErrCurrent, version)
		}
		return err
	}
	last := int64(-1)
	v, err := updateThis(ctx, func(done, total int64) {
		if total > 0 && done*10/total != last {
			last = done * 10 / total
			fmt.Printf("下载 %d%%\n", last*10)
		}
	})
	if errors.Is(err, update.ErrCurrent) {
		fmt.Printf("%v %s\n", err, version)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("已更新到 %s。正在运行的 remote coord 或窗口，重新启动以后才是新版本。\n", v)
	return nil
}
