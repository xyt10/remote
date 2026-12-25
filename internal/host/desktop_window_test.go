//go:build windows || darwin

package host

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/stream"
	"github.com/xyt10/remote/internal/window"
)

// The program's own window, on a real desktop: what the pages need has to
// work in it as in a browser.

const windowEnv = "REMOTE_TEST_WINDOW"

func init() {
	if os.Getenv(windowEnv) != "" {
		runtime.LockOSThread() // the window needs the main thread
	}
}

func TestMain(m *testing.M) {
	if url := os.Getenv(windowEnv); url != "" {
		gone := make(chan struct{})
		go func() { io.Copy(io.Discard, os.Stdin); close(gone) }()
		err := window.Run(window.Options{URL: url, Title: "Remote test", DataDir: os.Getenv(windowEnv + "_DIR"),
			Ready: func() { fmt.Println("ready") }, OpenURL: func(u string) { fmt.Println("open " + u) }, Close: gone,
			Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }})
		if err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

const windowPage = `<!DOCTYPE html><meta charset=utf-8><title>Remote test page</title>
<style>body{margin:0;background:#17353e;color:#fff;font:20px sans-serif}#b{position:fixed;inset:0;display:grid;place-items:center;background:#17353e}</style>
<div id=b tabindex=0>Remote</div><a id=dl href="/file" download="window test ✓.txt"></a>
<script>
const b = document.getElementById('b');
addEventListener('error', (e) => { b.textContent = e.message; });
addEventListener('unhandledrejection', (e) => { b.textContent = String(e.reason); });
const say = (k, v) => fetch('/say', { method: 'POST', body: JSON.stringify([k, v === undefined ? null : v]) });
const attempt = async (f) => { try { return await f(); } catch (e) { return 'error: ' + e; } };
let onclick = null, moved = 0;
b.addEventListener('mousedown', (e) => { say('mousedown', [e.clientX, e.clientY]); });
b.addEventListener('click', () => onclick && onclick());
addEventListener('keydown', (e) => { e.preventDefault(); say('key ' + e.code, [e.ctrlKey, e.altKey, e.metaKey]); });
document.addEventListener('fullscreenchange', () => setTimeout(() => say('fullscreen', [!!document.fullscreenElement, innerWidth, innerHeight, screen.width, screen.height]), 1500));
document.addEventListener('pointerlockchange', () => say('pointerlock', !!document.pointerLockElement));
document.addEventListener('pointerlockerror', () => say('pointerlock', 'error'));
addEventListener('mousemove', (e) => { if (document.pointerLockElement) { moved += Math.abs(e.movementX); say('moved', moved); } });
addEventListener('remote-toast', (e) => say('toast', e.detail));
const cmds = {
  async features() {
    const video = window.VideoDecoder ? (await VideoDecoder.isConfigSupported({ codec: 'avc1.42E01F' })).supported : 'missing';
    const audio = window.AudioDecoder ? (await AudioDecoder.isConfigSupported({ codec: 'opus', sampleRate: 48000, numberOfChannels: 2 })).supported : 'missing';
    const ctx = new AudioContext({ sampleRate: 48000 }); await new Promise((r) => setTimeout(r, 500));
    return { secure: isSecureContext, video, audio, sound: ctx.state, focus: document.hasFocus(), keyboard: !!navigator.keyboard?.lock,
      gamepads: !!navigator.getGamepads, size: [innerWidth, innerHeight, devicePixelRatio], agent: navigator.userAgent };
  },
  async clipboard() { await navigator.clipboard.writeText('window 剪贴板 ✓'); return navigator.clipboard.readText(); },
  async full() { onclick = async () => { onclick = null; say('fullscreen asked', await attempt(() => b.requestFullscreen())); say('keyboard lock', await attempt(async () => { await navigator.keyboard.lock(); return 'ok'; })); }; },
  async lock() { onclick = () => { onclick = null; b.requestPointerLock(); }; },
  async unlock() { document.exitPointerLock(); },
  async window() { await document.exitFullscreen(); },
  async download() { document.getElementById('dl').click(); },
  async link() { window.open('https://example.com/remote'); },
};
(async () => { for (;;) { const c = await (await fetch('/next')).text(); if (c) say('done ' + c, await attempt(cmds[c])); } })();
</script>`

func TestDesktopWindow(t *testing.T) {
	needDesktop(t)
	var mu sync.Mutex
	said := map[string]string{}
	cmds := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, windowPage)
	})
	mux.HandleFunc("GET /next", func(w http.ResponseWriter, r *http.Request) {
		select {
		case c := <-cmds:
			io.WriteString(w, c)
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("GET /file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, "downloaded")
	})
	mux.HandleFunc("POST /say", func(w http.ResponseWriter, r *http.Request) {
		var m [2]json.RawMessage
		json.NewDecoder(r.Body).Decode(&m)
		var k string
		json.Unmarshal(m[0], &k)
		mu.Lock()
		defer mu.Unlock()
		said[k] = string(m[1])
		if k != "moved" {
			t.Logf("page: %s: %s", k, m[1])
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	get := func(k string) string { mu.Lock(); defer mu.Unlock(); return said[k] }
	wait := func(k string) string {
		eventually(15*time.Second, func() bool { return get(k) != "" })
		return get(k)
	}
	do := func(c string) string {
		mu.Lock()
		delete(said, "done "+c)
		mu.Unlock()
		select {
		case cmds <- c:
		case <-time.After(15 * time.Second):
		}
		return wait("done " + c)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), windowEnv+"="+srv.URL+"/", windowEnv+"_DIR="+t.TempDir())
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lines := make(chan string, 10)
	go func() {
		for sc := bufio.NewScanner(out); sc.Scan(); {
			lines <- sc.Text()
		}
		close(lines)
	}()
	line := func(d time.Duration) string {
		select {
		case l := <-lines:
			return l
		case <-time.After(d):
			return "(nothing)"
		}
	}
	start := time.Now()
	if l := line(60 * time.Second); l != "ready" {
		saveWindow(t, "window-failed.jpg")
		t.Fatalf("the window says %s", l)
	}
	t.Logf("the window was ready after %v", time.Since(start).Round(time.Millisecond))
	time.Sleep(time.Second)

	var f struct {
		Secure   bool
		Video    any
		Audio    any
		Sound    string
		Focus    bool
		Keyboard bool
	}
	features := do("features")
	json.Unmarshal([]byte(features), &f)
	saveWindow(t, "window.jpg")
	if features == "" {
		t.Fatal("the page does not answer")
	}
	if !f.Secure || f.Video != true || f.Sound != "running" || !f.Focus {
		t.Errorf("something is missing: %+v", f)
	}
	if got := do("clipboard"); got != `"window 剪贴板 ✓"` {
		t.Errorf("clipboard: %s", got)
	}

	inj := newInjector(InjectorOptions{Logf: testLogf(t)})
	defer inj.Close()
	click := func() {
		inj.Inject(&stream.InputEvent{Type: stream.InputMouseAbs, X: 32768, Y: 32768})
		time.Sleep(200 * time.Millisecond)
		for _, down := range []bool{true, false} {
			inj.Inject(&stream.InputEvent{Type: stream.InputMouseBtn, Down: down})
			time.Sleep(60 * time.Millisecond)
		}
	}
	press := func(codes ...uint16) {
		for _, c := range codes {
			inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: c, Down: true})
			time.Sleep(50 * time.Millisecond)
		}
		for i := len(codes) - 1; i >= 0; i-- {
			inj.Inject(&stream.InputEvent{Type: stream.InputKey, Code: codes[i]})
			time.Sleep(50 * time.Millisecond)
		}
	}

	// The page keeps shortcuts that a browser would take for itself.
	mod := uint16(29) // Ctrl
	if runtime.GOOS == "darwin" {
		mod = 125 // Command
	}
	press(mod, 19) // R: reload
	press(mod, 17) // W: close
	press(63)      // F5
	for _, k := range []string{"key KeyR", "key KeyW", "key F5"} {
		if wait(k) == "" {
			t.Errorf("the page did not get %s", k)
		}
	}

	do("lock")
	click()
	if got := wait("pointerlock"); got != "true" {
		t.Errorf("pointer lock: %s", got)
	} else {
		// To and fro: on a Mac an injected movement takes the pointer along
		// even now, and outside of the window the page would get no more.
		for i := range 20 {
			inj.Inject(&stream.InputEvent{Type: stream.InputMouseRel, X: int32(200 - i%2*400)})
			time.Sleep(20 * time.Millisecond)
		}
		eventually(3*time.Second, func() bool { return len(get("moved")) >= 4 })
		t.Logf("moved %s", get("moved"))
		if len(get("moved")) < 4 {
			t.Errorf("a locked pointer moved by %s", get("moved"))
		}
		do("unlock")
	}

	do("full")
	click()
	var full []any
	json.Unmarshal([]byte(wait("fullscreen")), &full)
	saveWindow(t, "window-full.jpg")
	if len(full) != 5 || full[0] != true || full[1] != full[3] {
		t.Errorf("full screen: %v", full)
	}
	t.Logf("keyboard lock: %s", wait("keyboard lock"))
	if runtime.GOOS == "windows" {
		press(56, 15) // Alt+Tab
		press(125)    // Windows
		time.Sleep(time.Second)
		t.Logf("in full screen the page got Alt+Tab: %q, Windows: %q", get("key Tab"), get("key MetaLeft"))
		saveWindow(t, "window-keys.jpg")
		press(1)
		time.Sleep(time.Second)
		t.Logf("Esc: %q, full screen now %s", get("key Escape"), get("fullscreen"))
	}
	mu.Lock()
	delete(said, "fullscreen")
	mu.Unlock()
	do("window")
	wait("fullscreen")
	saveWindow(t, "window-back.jpg")

	do("link")
	if l := line(5 * time.Second); l != "open https://example.com/remote" {
		t.Errorf("a link to somewhere else: %s", l)
	}

	home, _ := os.UserHomeDir()
	file := filepath.Join(home, "Downloads", "window test ✓.txt")
	os.Remove(file)
	do("download")
	eventually(15*time.Second, func() bool { b, _ := os.ReadFile(file); return string(b) == "downloaded" })
	if b, err := os.ReadFile(file); string(b) != "downloaded" {
		t.Errorf("download: %q %v", b, err)
	}
	time.Sleep(time.Second)
	saveWindow(t, "window-download.jpg")
	os.Remove(file)

	in.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the window ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the window stays open")
	}
}

func saveWindow(t *testing.T, name string) {
	if b := desktopShot(t); b != nil {
		saveShot(t, name, b)
	}
}
