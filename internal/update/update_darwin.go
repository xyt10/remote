package update

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func quiet(*exec.Cmd) {}

// unpack gets Remote.app out of the download, or only the program in it if
// that is what runs here.
func unpack(ctx context.Context, path, target string) (string, func(), error) {
	dir, err := os.MkdirTemp(filepath.Dir(target), ".remote-update-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	out, err := exec.CommandContext(ctx, "/usr/bin/ditto", "-x", "-k", path, dir).CombinedOutput()
	app := filepath.Join(dir, "Remote.app")
	if err == nil {
		out, err = exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", app).CombinedOutput()
	}
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("解压新版本：%w: %s", err, strings.TrimSpace(string(out)))
	}
	if strings.HasSuffix(target, ".app") {
		return app, cleanup, nil
	}
	return filepath.Join(app, "Contents", "MacOS", "remote"), cleanup, nil
}

// proxy is that of the environment, or the one in the system's settings.
func proxy(r *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(r); u != nil || err != nil || isLocal(r) {
		return u, err
	}
	out, err := exec.CommandContext(r.Context(), "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return nil, nil
	}
	v := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if name, val, ok := strings.Cut(l, " : "); ok {
			v[strings.TrimSpace(name)] = strings.TrimSpace(val)
		}
	}
	if v["HTTPSEnable"] != "1" || v["HTTPSProxy"] == "" {
		return nil, nil
	}
	return parseProxy(v["HTTPSProxy"] + ":" + v["HTTPSPort"]), nil
}
