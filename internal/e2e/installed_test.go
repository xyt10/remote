package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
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
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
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
	var sound [][]byte // Opus packets of the last stream, with withSound
	withSound := false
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
		send(map[string]any{"type": "connect", "host": name, "audio": withSound, "video": stream.VideoParams{Codec: codec, FPS: 30, BitrateKbps: 8000}})
		sound = nil
		var data []byte // the last JPEG, or H.264 since the last keyframe
		frames, tail := 0, 0
		var end, firstFrame time.Time
		dialed := time.Now()
		for end.IsZero() || time.Now().Before(end) {
			ws.SetReadDeadline(time.Now().Add(30 * time.Second))
			if end.IsZero() && time.Since(dialed) > time.Minute {
				t.Fatalf("%s: no picture", shot)
			}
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
			if len(msg) > 14 && msg[0] == stream.KindAudio {
				sound = append(sound, msg[14:])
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

	// What the computer plays arrives here.
	tone := filepath.Join(t.TempDir(), "tone.wav")
	if msg, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=880:duration=6", "-ar", "48000", "-ac", "2", tone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, msg)
	}
	withSound = true
	watch("jpeg", "installed-sound", 6*time.Second, func(func(any)) {
		cmd := exec.Command("afplay", tone)
		if runtime.GOOS == "windows" {
			cmd = exec.Command("powershell", "-NoProfile", "-Command", "(New-Object Media.SoundPlayer '"+tone+"').PlaySync()")
		}
		if err := cmd.Start(); err != nil {
			t.Error(err)
			return
		}
		go cmd.Wait()
	})
	withSound = false
	if os.Getenv("REMOTE_NO_SOUND_CARD") == "" {
		checkTone(t, sound)
	}

	if runtime.GOOS == "windows" {
		watch("jpeg", "installed-gamepad", 30*time.Second, func(send func(any)) { go testGamepad(t, send) })
		if setUpUAC(t) {
			watch("jpeg", "uac-minimize", 3*time.Second, func(send func(any)) { pressKeys(send, 125, 50) }) // Win+M
			openUAC(t)
			// As one would by hand: click, then type a password.
			watch("jpeg", "uac-click", 5*time.Second, func(send func(any)) {
				send([]byte{5, stream.InputMouseAbs, 0x30, 0, 0x40, 0})
				time.Sleep(200 * time.Millisecond)
				for _, down := range []byte{1, 0} {
					send([]byte{3, stream.InputMouseBtn, 0, down})
					time.Sleep(50 * time.Millisecond)
				}
			})
			if !within(60*time.Second, secureDesktop) {
				t.Errorf("no administrator prompt on the secure desktop: %s", uacLog())
			}
			watch("jpeg", "uac-prompt", 8*time.Second, nil)
			watch("jpeg", "uac-approved", 6*time.Second, func(send func(any)) {
				typeText(send, os.Getenv("REMOTE_TEST_PASSWORD"))
				time.Sleep(300 * time.Millisecond)
				pressKeys(send, 28)
			})
			if !within(10*time.Second, func() bool { return uacDone() }) {
				t.Errorf("the administrator prompt was not approved: %s", uacLog())
			}
		}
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

	// And unlock it again, with the password typed from afar.
	password := os.Getenv("REMOTE_TEST_PASSWORD")
	if password == "" {
		t.Log("REMOTE_TEST_PASSWORD is not set: not unlocking")
		return
	}
	if !secureDesktop() {
		t.Error("the screen is not locked")
	}
	enter := func(send func(any)) {
		time.Sleep(time.Second)
		pressKeys(send, 14) // the space from before
		typeText(send, password)
		time.Sleep(500 * time.Millisecond)
		pressKeys(send, 28)
	}
	watch("jpeg", "unlocked", 10*time.Second, enter)
	if os.Getenv("REMOTE_TEST_PASSWORD_WRONG") != "" {
		// See the picture for what was typed.
		t.Log("the user's password is not known here: unlocking NOT tested")
		if !secureDesktop() {
			t.Error("a wrong password unlocked the screen")
		}
	} else if !within(10*time.Second, func() bool { return !secureDesktop() }) {
		t.Fatal("the password did not unlock the screen")
	}

	// The sign-in screen nobody has signed in on yet, as after a start.
	if runtime.GOOS == "linux" {
		return
	}
	// connect starts a stream that may end at any time.
	connect := func() (send func(any), hangUp func() error) {
		t.Helper()
		ws, err := websocket.Dial("ws"+strings.TrimPrefix(base, "http")+"/api/session", "", base)
		if err != nil {
			t.Fatal(err)
		}
		send = func(v any) {
			if b, ok := v.([]byte); ok {
				websocket.Message.Send(ws, b)
				return
			}
			b, _ := json.Marshal(v)
			websocket.Message.Send(ws, string(b))
		}
		send(map[string]any{"type": "connect", "host": name, "video": stream.VideoParams{Codec: "jpeg", FPS: 5}})
		go io.Copy(io.Discard, ws)
		time.Sleep(3 * time.Second)
		return send, ws.Close
	}
	func() {
		// With the pointer moving meanwhile, as when someone afar chooses
		// "Login Window..." from the menu.
		send, hangUp := connect()
		defer hangUp()
		stop := make(chan struct{})
		go func() {
			defer close(stop)
			for i := range 300 {
				send([]byte{5, stream.InputMouseAbs, byte(0x40 + i%64), 0, 0x90, 0})
				time.Sleep(10 * time.Millisecond)
			}
		}()
		time.Sleep(time.Second)
		leaveConsole(t)
		<-stop
	}()
	time.Sleep(12 * time.Second) // another host takes over
	if code := call("GET", "/api/files/list?"+q, nil, &list); code == 200 {
		t.Error("files are served although nobody is signed in")
	}
	watch("jpeg", "signin", 5*time.Second, nil)
	if runtime.GOOS == "darwin" {
		// macOS 15 asks once more whether this program may record the
		// screen: click on Allow, in the middle at 43 or 54 % of the height.
		watch("jpeg", "signin-allowed", 6*time.Second, func(send func(any)) { clickAt(send, 0x6D, 0x8B) })
		watch("jpeg", "signin-ready", 5*time.Second, nil)
	}
	if slices.Contains(features, any("sas")) {
		watch("jpeg", "signin-sas", 5*time.Second, func(send func(any)) {
			send(map[string]any{"type": "action", "action": "sas"})
		})
	}
	signIn := func() {
		t.Helper()
		// Signing in ends this session's stream.
		send, hangUp := connect()
		defer hangUp()
		if user := signInUser(t); user != "" {
			typeText(send, user)
			pressKeys(send, 15) // Tab
		}
		enter(send)
		if !within(40*time.Second, onConsole) {
			hangUp()
			watch("jpeg", "signin-failed", 4*time.Second, nil)
			t.Fatal("signing in from the sign-in screen failed")
		}
	}
	signIn()
	time.Sleep(8 * time.Second)
	first := name
	if runtime.GOOS == "darwin" {
		// Another user than before, so another host. This one's password is
		// known, so the screen can be unlocked.
		secondHost(t)
		name = "second"
		if !within(4*time.Minute, func() bool {
			r, err := http.Get(base + "/api/peers")
			if err != nil {
				return false
			}
			defer r.Body.Close()
			b, _ := io.ReadAll(r.Body)
			return bytes.Contains(b, []byte(`"second"`))
		}) {
			t.Fatal("the host of the other user does not show up")
		}
	}
	// A Mac is very busy after the first sign-in of a user, and longer looks
	// from here on allow for a rest of that.
	settle(t)
	watch("jpeg", "signed-in", 10*time.Second, nil)
	if runtime.GOOS == "darwin" {
		// The same question again, a little higher.
		watch("jpeg", "signed-in-allowed", 15*time.Second, func(send func(any)) { clickAt(send, 0x68, 0x85) })
		watch("jpeg", "signed-in-locked", 20*time.Second, func(send func(any)) {
			send(map[string]any{"type": "action", "action": "lock"})
		})
		if !within(5*time.Second, secureDesktop) {
			t.Fatal("the screen is not locked")
		}
		watch("jpeg", "signed-in-unlocked", 15*time.Second, func(send func(any)) {
			pressKeys(send, 57)
			enter(send)
		})
		if !within(10*time.Second, func() bool { return !secureDesktop() }) {
			t.Fatal("the password did not unlock the screen")
		}
		// Back to the sign-in screen, and in again: this user's host was
		// only waiting.
		settle(t)
		leaveAgain(t)
		time.Sleep(12 * time.Second)
		name = first
		watch("jpeg", "signin-again", 5*time.Second, nil)
		signIn()
		time.Sleep(12 * time.Second)
		name = "second"
		watch("jpeg", "signed-in-again", 10*time.Second, nil)
	}
}

// settle waits until a Mac has caught up with its work, so that the test does
// not judge the host by a computer that hardly answers at all.
func settle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		return
	}
	load := func() float64 {
		out, _ := exec.Command("sysctl", "-n", "vm.loadavg").Output() // { 2.10 3.20 4.30 }
		var one float64
		fmt.Sscanf(strings.TrimSpace(string(out)), "{ %f", &one)
		return one
	}
	start, before := time.Now(), load()
	within(3*time.Minute, func() bool { return load() < 2*float64(runtime.NumCPU()) })
	t.Logf("load %.1f on %d processors, %.1f after %v", before, runtime.NumCPU(), load(), time.Since(start).Round(time.Second))
}

func within(d time.Duration, f func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if f() {
			return true
		}
	}
	return f()
}

// pressKeys presses keys together.
func pressKeys(send func(any), codes ...byte) {
	for _, c := range codes {
		send([]byte{4, stream.InputKey, 0, c, 1})
		time.Sleep(50 * time.Millisecond)
	}
	for i := len(codes) - 1; i >= 0; i-- {
		send([]byte{4, stream.InputKey, 0, codes[i], 0})
		time.Sleep(50 * time.Millisecond)
	}
}

// clickAt clicks in the middle of the screen at these heights (of 256).
func clickAt(send func(any), heights ...byte) {
	for _, y := range heights {
		send([]byte{5, stream.InputMouseAbs, 0x80, 0, y, 0x30})
		time.Sleep(500 * time.Millisecond)
		for _, down := range []byte{1, 0} {
			send([]byte{3, stream.InputMouseBtn, 0, down})
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func typeText(send func(any), s string) {
	send(append([]byte{byte(1 + len(s)), stream.InputText}, s...))
}

// checkTone decodes Opus packets and wants to hear something.
func checkTone(t *testing.T, packets [][]byte) {
	t.Helper()
	var ogg bytes.Buffer
	seq := uint32(0)
	page := func(flags byte, granule uint64, body []byte) {
		h := append([]byte("OggS"), 0, flags)
		h = binary.LittleEndian.AppendUint64(h, granule)
		h = binary.LittleEndian.AppendUint32(h, 1)
		h = binary.LittleEndian.AppendUint32(h, seq)
		h = append(h, 0, 0, 0, 0, byte(len(body)/255+1))
		for n := len(body); n >= 0; n -= 255 {
			h = append(h, byte(min(n, 255)))
		}
		h = append(h, body...)
		crc := uint32(0)
		for _, b := range h {
			crc ^= uint32(b) << 24
			for range 8 {
				if crc&(1<<31) != 0 {
					crc = crc<<1 ^ 0x04c11db7
				} else {
					crc <<= 1
				}
			}
		}
		binary.LittleEndian.PutUint32(h[22:], crc)
		ogg.Write(h)
		seq++
	}
	page(2, 0, append([]byte("OpusHead\x01\x02\x00\x00"), 0x80, 0xbb, 0, 0, 0, 0, 0))
	page(0, 0, append([]byte("OpusTags"), make([]byte, 8)...))
	for i, p := range packets {
		page(0, uint64(i+1)*480, p)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-i", "pipe:0", "-af", "highpass=f=600,lowpass=f=1200,volumedetect", "-f", "null", "-")
	cmd.Stdin = &ogg
	out, err := cmd.CombinedOutput()
	m := regexp.MustCompile(`max_volume: (-?[0-9.]+) dB`).FindSubmatch(out)
	if err != nil || m == nil {
		t.Errorf("sound: %d packets, %v %s", len(packets), err, out)
		return
	}
	peak, _ := strconv.ParseFloat(string(m[1]), 64)
	t.Logf("sound: %d packets, peak %.1f dB", len(packets), peak)
	if len(packets) < 400 || peak < -40 {
		t.Errorf("the tone did not arrive (%d packets, peak %.1f dB)", len(packets), peak)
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
