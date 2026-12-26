package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// site serves one release with one file.
func site(t *testing.T, name string, content, listed []byte) {
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/tag/v1.2.3", http.StatusFound)
	})
	mux.HandleFunc("/download/v1.2.3/SHA256SUMS.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%x  other\n%x  %s\n", sha256.Sum256([]byte("other")), sha256.Sum256(listed), name)
	})
	mux.HandleFunc("/download/v1.2.3/"+name, func(w http.ResponseWriter, r *http.Request) {
		if name != "stuck" {
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
			return
		}
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	s := httptest.NewServer(mux)
	old := Site
	Site = s.URL
	t.Cleanup(func() { Site = old; s.Close() })
}

func left(t *testing.T, dir string, want ...string) {
	t.Helper()
	var got []string
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		got = append(got, e.Name())
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("left in the folder: %q, want %q", got, want)
	}
}

func TestLatest(t *testing.T) {
	site(t, "p", nil, nil)
	if v, err := Latest(context.Background()); v != "1.2.3" || err != nil {
		t.Errorf("Latest = %q, %v", v, err)
	}
	Site += "/nothing"
	if v, err := Latest(context.Background()); err == nil {
		t.Errorf("Latest = %q without a release", v)
	}
}

func TestFetch(t *testing.T) {
	good := bytes.Repeat([]byte("program"), 100_000)
	site(t, "p", good, good)
	dir := t.TempDir()
	target := filepath.Join(dir, "remote")
	os.WriteFile(target, []byte("old"), 0o755)
	var done, total int64
	d, err := fetch(context.Background(), "1.2.3", "p", target, nil, func(a, b int64) { done, total = a, b })
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(d.Path); !bytes.Equal(b, good) {
		t.Error("another file than on the server")
	}
	if done != int64(len(good)) || total != done {
		t.Errorf("progress ended at %d of %d", done, total)
	}
	d.Remove()

	// From somebody who has it: the same bytes only.
	d, err = fetch(context.Background(), "1.2.3", "p", target, bytes.NewReader(good), nil)
	if err != nil {
		t.Fatal(err)
	}
	d.Remove()
	for _, bad := range []io.Reader{strings.NewReader("evil"), bytes.NewReader(good[1:]), strings.NewReader("")} {
		if _, err := fetch(context.Background(), "1.2.3", "p", target, bad, nil); err == nil {
			t.Error("took a program that was not published")
		}
	}
	if _, err := fetch(context.Background(), "1.2.3", "missing", target, nil, nil); err == nil {
		t.Error("took a file without a checksum")
	}
	left(t, dir, "remote")
	if b, _ := os.ReadFile(target); string(b) != "old" {
		t.Error("the program changed")
	}
}

func TestFetchTampered(t *testing.T) {
	site(t, "p", []byte("changed on the way"), []byte("published"))
	dir := t.TempDir()
	if _, err := fetch(context.Background(), "1.2.3", "p", filepath.Join(dir, "remote"), nil, nil); err == nil {
		t.Error("took a changed file")
	}
	left(t, dir)
}

func TestFetchStalled(t *testing.T) {
	defer func(d time.Duration) { stall = d }(stall)
	stall = 300 * time.Millisecond
	site(t, "stuck", nil, []byte("x"))
	start := time.Now()
	_, err := fetch(context.Background(), "1.2.3", "stuck", filepath.Join(t.TempDir(), "remote"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "停住") || time.Since(start) > 10*time.Second {
		t.Errorf("after %v: %v", time.Since(start), err)
	}
}

func TestInstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("scripts/ci-installed-host.sh does it with the real program")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "remote")
	install := func(script string) error {
		os.WriteFile(target, []byte("old"), 0o755)
		p := filepath.Join(dir, ".new")
		os.WriteFile(p, []byte(script), 0o600)
		d := &Download{Version: "1.2.3", Path: p, target: target}
		defer d.Remove()
		return d.Install(context.Background())
	}
	for _, bad := range []string{"#!/bin/sh\necho 1.2.4\n", "#!/bin/sh\necho 1.2.3; exit 1\n", "no program"} {
		if err := install(bad); err == nil {
			t.Errorf("installed %q", bad)
		}
		if b, _ := os.ReadFile(target); string(b) != "old" {
			t.Errorf("the program changed for %q", bad)
		}
		left(t, dir, "remote")
	}
	good := "#!/bin/sh\necho 1.2.3\necho more\n"
	if err := install(good); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != good {
		t.Error("not replaced")
	}
	left(t, dir, "remote")
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		theirs, ours string
		want         bool
	}{{"v0.10.0", "0.9.9", true}, {"v0.2.0", "0.2.0", false}, {"0.2.0", "0.3.0", false}, {"v1.0.0", "dev", true}, {"", "0.1.0", false}} {
		if Newer(c.theirs, c.ours) != c.want {
			t.Errorf("Newer(%q, %q) != %v", c.theirs, c.ours, c.want)
		}
	}
}

// The names have to be those that the release workflow publishes.
func TestFile(t *testing.T) {
	for want, got := range map[string]string{
		"remote-windows-amd64.exe":     file("windows", "amd64", true),
		"remote-windows-arm64.exe":     file("windows", "arm64", true),
		"Remote-mac-intel.zip":         file("darwin", "amd64", true),
		"Remote-mac-apple-silicon.zip": file("darwin", "arm64", true),
		"remote-linux-amd64-desktop":   file("linux", "amd64", true),
		"remote-linux-arm64":           file("linux", "arm64", false),
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

func TestParseProxy(t *testing.T) {
	for in, want := range map[string]string{"127.0.0.1:7890": "http://127.0.0.1:7890", "socks5://a:1": "socks5://a:1"} {
		if u := parseProxy(in); u == nil || u.String() != want {
			t.Errorf("parseProxy(%q) = %v", in, u)
		}
	}
	if parseProxy("") != nil {
		t.Error("a proxy out of nothing")
	}
}
