package host

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/xyt10/remote/internal/clip"
)

// Pictures and files on the real clipboard, exchanged with what the system
// itself uses.
func TestPlatformClipboardContent(t *testing.T) {
	cb := newClipboard()
	rich := Rich(cb)
	if rich == nil {
		if desktopCI() {
			t.Fatal("no clipboard")
		}
		t.Skip("no clipboard tool")
	}
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	img.SetNRGBA(3, 2, color.NRGBA{255, 0, 0, 255})
	pic, _ := toPNG(img)
	if err := rich.WriteContent(clip.Content{Image: pic}); err != nil {
		if desktopCI() {
			t.Fatal(err)
		}
		t.Skipf("clipboard not usable here: %v", err)
	}
	c, err := rich.ReadContent()
	if err != nil || !bytes.Equal(c.Image, pic) || c.Text != "" || c.Files != nil {
		t.Fatalf("read back %d bytes, want %d: %+v %v", len(c.Image), len(pic), c.Kind(), err)
	}

	dir := t.TempDir()
	a, b := filepath.Join(dir, "报告 1 +%20#.txt"), filepath.Join(dir, "folder")
	os.WriteFile(a, []byte("x"), 0o644)
	os.Mkdir(b, 0o755)
	want := []string{a, b}
	real := func(ps []string) (out []string) { // the Mac's /var is a link
		for _, p := range ps {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				p = r
			}
			out = append(out, p)
		}
		return out
	}
	seq := rich.Seq()
	if err := rich.WriteContent(clip.Content{Files: want}); err != nil {
		t.Fatal(err)
	}
	if c, err = rich.ReadContent(); err != nil || !slices.Equal(real(c.Files), real(want)) {
		t.Fatalf("read back %q, want %q: %v", c.Files, want, err)
	}
	if seq != 0 && seq == rich.Seq() {
		t.Error("the change counter did not move")
	}

	// Now with others.
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	shot := filepath.Join(dir, "shot.png")
	os.WriteFile(shot, pic, 0o644)
	var pasted, copyFile, copyPicture func() string
	switch runtime.GOOS {
	case "windows":
		ps := func(s string) string {
			return run("powershell.exe", "-NoProfile", "-STA", "-Command", "$ErrorActionPreference='Stop'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; Add-Type -AssemblyName System.Windows.Forms, System.Drawing; "+s)
		}
		pasted = func() string {
			return ps(`$c=[Windows.Forms.Clipboard]; if ($c::ContainsFileDropList()) { $c::GetFileDropList() } elseif ($c::ContainsImage()) { $i=$c::GetImage(); "$($i.Width)x$($i.Height) $($i.GetPixel(3,2).Name) $($i.GetPixel(4,2).Name)" }`)
		}
		copyFile = func() string { return ps(`Set-Clipboard -LiteralPath '` + a + `'`) }
		copyPicture = func() string {
			return ps(`[Windows.Forms.Clipboard]::SetImage([Drawing.Image]::FromFile('` + shot + `'))`)
		}
	case "darwin":
		pasted = func() string { return run("osascript", "-e", "clipboard info") }
		copyFile = func() string {
			return run("osascript", "-e", `tell application "Finder" to set the clipboard to (POSIX file "`+a+`")`)
		}
		copyPicture = func() string {
			return run("osascript", "-e", `set the clipboard to (read (POSIX file "`+shot+`") as «class PNGf»)`)
		}
	default:
		return
	}
	got := pasted()
	t.Logf("others see the files as %q", got)
	if runtime.GOOS == "windows" && !(strings.Contains(got, filepath.Base(a)) && strings.Contains(got, b)) || runtime.GOOS == "darwin" && !strings.Contains(got, "furl") {
		t.Error("others do not see the files")
	}
	if err := rich.WriteContent(clip.Content{Image: pic}); err != nil {
		t.Fatal(err)
	}
	got = pasted()
	t.Logf("others see the picture as %q", got)
	if runtime.GOOS == "windows" && got != "40x30 ffff0000 ffffffff" || runtime.GOOS == "darwin" && !strings.Contains(got, "PNGf") {
		t.Error("others do not see the picture")
	}
	copyFile()
	if c, err := rich.ReadContent(); err != nil || !slices.Equal(real(c.Files), real([]string{a})) {
		t.Errorf("a copied file is %q (%s), want %q: %v", c.Files, c.Kind(), a, err)
	}
	copyPicture()
	c, err = rich.ReadContent()
	if err != nil || c.Kind() != "image" {
		t.Fatalf("a copied picture is %q: %v", c.Kind(), err)
	}
	p, err := png.Decode(bytes.NewReader(c.Image))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(p.At(3, 2)).(color.NRGBA); p.Bounds().Dx() != 40 || got.R < 200 || got.G > 80 || got.B > 80 {
		t.Errorf("a copied picture: %v, %v", p.Bounds(), got)
	}
	rich.Write("nothing")
}
