package main

import (
	"errors"
	"flag"
	"fmt"
	"os/exec"

	"github.com/xyt10/remote/internal/bundle"
	"github.com/xyt10/remote/internal/ui"
)

// runSetup prepares this computer to be a host: it unpacks the bundled
// ffmpeg and installs the drivers the host needs (ViGEmBus on Windows,
// BlackHole on macOS, uinput access on Linux). Run it once, sitting at the
// machine: driver installs ask for administrator approval.
func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	fs.Parse(args)
	fmt.Println("准备主机需要的组件：")
	ok := setupFFmpeg()
	if !setupPlatform() {
		ok = false
	}
	if !ok {
		return errors.New("有组件没装好，见上面的说明")
	}
	fmt.Println("全部就绪。")
	return nil
}

func setupFFmpeg() bool {
	p, err := bundle.Path(bundle.FFmpeg)
	switch {
	case err == nil:
		fmt.Println("  ✓ ffmpeg（内置）:", p)
		return true
	case !errors.Is(err, bundle.ErrNotBundled):
		fmt.Println("  ✗ 内置的 ffmpeg 解压失败:", err)
		return false
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		fmt.Println("  ✓ ffmpeg:", p)
		return true
	}
	fmt.Println("  ✗ 没有 ffmpeg：这个版本没有内置，请安装 ffmpeg 并放进 PATH（https://ffmpeg.org/download.html）")
	return false
}

func runLicenses() error {
	n := bundle.Notices()
	if n == "" {
		n = "这个版本没有内置第三方程序。"
	}
	fmt.Printf("%s\n\n===== 界面字体 Archivo =====\n\n%s\n", n, ui.FontLicense)
	return nil
}

// bundledSummary lists the embedded programs for `remote version`.
func bundledSummary() string {
	var s string
	for _, id := range []string{bundle.FFmpeg, bundle.ViGEmBus, bundle.BlackHole} {
		if f, ok := bundle.Info(id); ok {
			s += fmt.Sprintf("  内置 %s: %s\n", id, f.Version)
		}
	}
	return s
}
