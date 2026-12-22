package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/stream"
)

// TestInstalledHost connects to a host that `remote install host` put on
// this machine, the way another computer would: pair with the PIN from the
// admin page, watch the screen, move the mouse, use the clipboard, transfer
// files, and finally lock the screen. It needs a machine to itself and
// leaves it locked, so it only runs when REMOTE_INSTALLED_HOST is set, with
// the coordinator in REMOTE_CONTROL and REMOTE_AUTHKEY.
func TestInstalledHost(t *testing.T) {
	if os.Getenv("REMOTE_INSTALLED_HOST") == "" {
		t.Skip("set REMOTE_INSTALLED_HOST=1 on a machine with an installed host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cn, err := mesh.Start(ctx, mesh.Config{ControlURL: os.Getenv("REMOTE_CONTROL"), AuthKey: os.Getenv("REMOTE_AUTHKEY"),
		Name: "laptop", StateDir: t.TempDir(), Logf: logf(t)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(client.New(cn, logf(t)).Handler())
	defer ts.Close()
	base := ts.URL
	name := ""
	for end := time.Now().Add(time.Minute); name == ""; time.Sleep(200 * time.Millisecond) {
		for _, p := range cn.Peers() {
			if p.Host && p.Online {
				name = p.Name
			}
		}
		if time.Now().After(end) {
			t.Fatal("the installed host never came online")
		}
	}

	pin := func() string {
		r, err := http.Get("http://127.0.0.1:47990/api/state")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var st struct{ Pending []struct{ PIN string } }
		json.NewDecoder(r.Body).Decode(&st)
		if len(st.Pending) == 0 {
			return ""
		}
		return st.Pending[0].PIN
	}
	var hello map[string]any
	// watch streams for a while and returns the last picture.
	watch := func(codec, shot string, d time.Duration, during func(send func(any))) (msgs []map[string]any) {
		t.Helper()
		ws, err := websocket.Dial("ws"+strings.TrimPrefix(base, "http")+"/api/session", "", base)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		send := func(v any) {
			if b, ok := v.([]byte); ok {
				websocket.Message.Send(ws, b)
				return
			}
			b, _ := json.Marshal(v)
			websocket.Message.Send(ws, string(b))
		}
		send(map[string]any{"type": "connect", "host": name, "video": stream.VideoParams{Codec: codec, FPS: 30, BitrateKbps: 8000}})
		var data []byte // the last JPEG, or H.264 since the last keyframe
		frames, tail := 0, 0
		var end, firstFrame time.Time
		dialed := time.Now()
		for end.IsZero() || time.Now().Before(end) {
			ws.SetReadDeadline(time.Now().Add(30 * time.Second))
			var msg []byte
			if err := websocket.Message.Receive(ws, &msg); err != nil {
				t.Fatalf("%s: %v after %d frames", shot, err, frames)
			}
			if len(msg) > 0 && msg[0] == '{' {
				var m map[string]any
				json.Unmarshal(msg, &m)
				msgs = append(msgs, m)
				switch m["type"] {
				case "hello":
					hello = m
				case "pair_required", "pair_failed":
					p := ""
					for i := 0; i < 50 && p == ""; i++ {
						time.Sleep(100 * time.Millisecond)
						p = pin()
					}
					pinPicture(t)
					send(map[string]any{"type": "pin", "pin": p})
				case "error":
					t.Fatalf("%s: %v", shot, m["error"])
				case "notice":
					t.Logf("%s: notice %v", shot, m["notice"])
				}
				continue
			}
			if len(msg) < 14 || msg[0] != stream.KindVideo {
				continue
			}
			if frames == 0 {
				firstFrame = time.Now()
				end = firstFrame.Add(d)
				if during != nil {
					during(send)
				}
			}
			frames++
			if time.Until(end) < d/3 {
				tail++
			}
			if codec == "jpeg" || msg[1]&stream.FlagKeyframe != 0 {
				data = nil
			}
			data = append(data, msg[14:]...)
		}
		t.Logf("%s: first frame after %v, then %d frames in %v (%d in the last third)", shot, firstFrame.Sub(dialed).Round(time.Millisecond), frames, d, tail)
		if tail < 3 {
			t.Errorf("%s: the picture stopped", shot)
		}
		if codec == "h264" {
			in, out := filepath.Join(t.TempDir(), "in.h264"), filepath.Join(t.TempDir(), "out.jpg")
			os.WriteFile(in, data, 0o600)
			if msg, err := exec.Command("ffmpeg", "-loglevel", "error", "-y", "-f", "h264", "-i", in, "-update", "1", "-q:v", "3", out).CombinedOutput(); err != nil {
				t.Fatalf("%s: decode: %v %s", shot, err, msg)
			}
			data, _ = os.ReadFile(out)
		}
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			t.Errorf("%s: %v", shot, err)
		}
		if dir := os.Getenv("REMOTE_DESKTOP_OUT"); dir != "" {
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, shot+".jpg"), data, 0o644)
		}
		return msgs
	}

	watch("h264", "installed-h264", 5*time.Second, nil)
	t.Logf("hello: %v", hello)
	features, _ := hello["features"].([]any)
	want := []string{"clipboard", "files", "lock", "text"}
	if runtime.GOOS == "windows" {
		want = append(want, "secure", "sas")
	}
	for _, f := range want {
		if !slices.Contains(features, any(f)) {
			t.Errorf("the host does not offer %q", f)
		}
	}

	const clip = "installed host ✓ 剪贴板"
	watch("jpeg", "installed-jpeg", 5*time.Second, func(send func(any)) {
		send(map[string]any{"type": "clipboard", "text": clip})
		send([]byte{5, stream.InputMouseAbs, 0x40, 0, 0x40, 0}) // a quarter in
	})
	if got := localClipboard(t); strings.TrimSpace(got) != clip {
		t.Errorf("clipboard = %q, want %q", got, clip)
	}
	if x, y, ok := localPointer(t); ok && (x < 100 || y < 100 || x > 1200 || y > 900) {
		t.Errorf("the pointer is at %d,%d", x, y)
	}

	// Files: with the user's rights, starting in the user's home.
	var peers struct{ Token string }
	call := func(method, path string, body []byte, v any) int {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
		req.Header.Set("X-Remote-Token", peers.Token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		json.NewDecoder(r.Body).Decode(v)
		return r.StatusCode
	}
	call("GET", "/api/peers", nil, &peers)
	home, _ := os.UserHomeDir()
	var list struct{ Path string }
	q := "host=" + url.QueryEscape(name)
	if code := call("GET", "/api/files/list?"+q, nil, &list); code != 200 || !strings.EqualFold(list.Path, home) {
		t.Errorf("file list starts at %q (%d), want %q", list.Path, code, home)
	}
	var up struct{ Path, Error string }
	if code := call("POST", "/api/files/put?"+q+"&name=remote-ci.txt", []byte("hello"), &up); code != 200 {
		t.Errorf("upload: %d %s", code, up.Error)
	} else if b, err := os.ReadFile(up.Path); err != nil || string(b) != "hello" || !strings.HasPrefix(strings.ToLower(up.Path), strings.ToLower(home)) {
		t.Errorf("uploaded to %q: %q %v", up.Path, b, err)
	}
	if runtime.GOOS == "windows" {
		// Only administrators may look at the service's own files; the
		// runner's user is one, so ask for a place even they may not see.
		var res struct{ Error string }
		code := call("GET", "/api/files/list?"+q+"&path="+url.QueryEscape(`C:\System Volume Information`), nil, &res)
		if code == 200 {
			t.Error("the host lists files with the rights of LocalSystem")
		}
		t.Logf("protected folder: %d %s", code, res.Error)
	}

	// Lock the screen while watching: the picture has to go on.
	watch("h264", "locked-h264", 9*time.Second, func(send func(any)) {
		send(map[string]any{"type": "action", "action": "lock"})
	})
	watch("jpeg", "locked-jpeg", 5*time.Second, func(send func(any)) {
		send([]byte{4, stream.InputKey, 0, 57, 1, 4, stream.InputKey, 0, 57, 0}) // space: leaves the clock, shows the password box
	})
	if slices.Contains(features, any("sas")) {
		watch("jpeg", "locked-sas", 5*time.Second, func(send func(any)) {
			send(map[string]any{"type": "action", "action": "sas"})
		})
	}
}

func localClipboard(t *testing.T) string {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell", "-NoProfile", "-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8; Get-Clipboard -Raw")
	} else {
		cmd = exec.Command("pbpaste")
		cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8")
	}
	b, err := cmd.Output()
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

func localPointer(t *testing.T) (x, y int, ok bool) {
	if runtime.GOOS != "windows" {
		return 0, 0, false
	}
	b, err := exec.Command("powershell", "-NoProfile", "-Command", "Add-Type -AssemblyName System.Windows.Forms; $p=[System.Windows.Forms.Cursor]::Position; ConvertTo-Json @($p.X,$p.Y)").Output()
	var p []int
	if err != nil || json.Unmarshal(b, &p) != nil || len(p) != 2 {
		t.Errorf("pointer: %v %s", err, b)
		return 0, 0, false
	}
	t.Logf("pointer at %v", p)
	return p[0], p[1], true
}

// pinPicture takes a picture of the PIN window for a person to look at.
func pinPicture(t *testing.T) {
	dir := os.Getenv("REMOTE_DESKTOP_OUT")
	in := map[string][]string{
		"windows": {"-f", "gdigrab", "-i", "desktop"},
		"darwin":  {"-f", "avfoundation", "-i", "Capture screen 0:none"},
	}[runtime.GOOS]
	if dir == "" || in == nil {
		return
	}
	time.Sleep(3 * time.Second)
	os.MkdirAll(dir, 0o755)
	args := append([]string{"-loglevel", "error", "-y"}, in...)
	args = append(args, "-frames:v", "1", "-q:v", "3", filepath.Join(dir, "installed-pin.jpg"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if msg, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		t.Logf("PIN picture: %v %s", err, msg)
	}
}
