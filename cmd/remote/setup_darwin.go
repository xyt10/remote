//go:build darwin

package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/xyt10/remote/internal/bundle"
	"github.com/xyt10/remote/internal/host"
)

func blackHoleInstalled() bool {
	m, _ := filepath.Glob("/Library/Audio/Plug-Ins/HAL/BlackHole*.driver")
	return len(m) > 0
}

func setupPlatform() bool {
	ok := true
	if host.SystemAudioBuiltIn() {
		fmt.Println("  ✓ 系统声音：直接采集，不需要驱动")
	} else {
		ok = setupBlackHole()
	}
	fmt.Println("  … 权限：主机第一次启动时，macOS 会请你在 系统设置 → 隐私与安全性 里打开「屏幕录制」和「辅助功能」")
	return ok
}

// setupBlackHole: before macOS 13 there is no way to record what the
// computer plays, except through a loopback audio driver.
func setupBlackHole() bool {
	if blackHoleInstalled() {
		fmt.Println("  ✓ 回环声卡 BlackHole 已安装")
	} else {
		p, err := bundle.Path(bundle.BlackHole)
		switch {
		case errors.Is(err, bundle.ErrNotBundled):
			fmt.Println("  ✗ 没有回环声卡 BlackHole：这个版本没有内置，请从 https://existential.audio/blackhole/ 下载安装（不需要声音可以忽略）")
			return false
		case err != nil:
			fmt.Println("  ✗ BlackHole 安装包解压失败:", err)
			return false
		}
		fmt.Println("  … 安装回环声卡 BlackHole（需要输入这台 Mac 的登录密码）")
		if err := run("sudo", "installer", "-pkg", p, "-target", "/"); err != nil || !blackHoleInstalled() {
			fmt.Println("  ✗ BlackHole 没有装上:", err)
			return false
		}
		fmt.Println("  ✓ 回环声卡 BlackHole 已安装")
	}
	fmt.Println(`    让声音同时进扬声器和 BlackHole：在打开的"音频 MIDI 设置"里点左下角 +，`)
	fmt.Println(`    选"创建多输出设备"，勾选你的扬声器和 BlackHole，再在 系统设置 → 声音 里把输出设为它。`)
	run("open", "-a", "Audio MIDI Setup")
	return true
}
