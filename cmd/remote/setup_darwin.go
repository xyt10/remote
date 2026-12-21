//go:build darwin

package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/xyt10/remote/internal/bundle"
)

func blackHoleInstalled() bool {
	m, _ := filepath.Glob("/Library/Audio/Plug-Ins/HAL/BlackHole*.driver")
	return len(m) > 0
}

func setupPlatform() bool {
	ok := true
	if blackHoleInstalled() {
		fmt.Println("  ✓ 回环声卡 BlackHole 已安装")
	} else {
		p, err := bundle.Path(bundle.BlackHole)
		switch {
		case errors.Is(err, bundle.ErrNotBundled):
			fmt.Println("  ✗ 没有回环声卡 BlackHole：这个版本没有内置，请从 https://existential.audio/blackhole/ 下载安装（不需要声音可以忽略）")
			ok = false
		case err != nil:
			fmt.Println("  ✗ BlackHole 安装包解压失败:", err)
			ok = false
		default:
			fmt.Println("  … 安装回环声卡 BlackHole（需要输入这台 Mac 的登录密码）")
			if err := run("sudo", "installer", "-pkg", p, "-target", "/"); err != nil || !blackHoleInstalled() {
				fmt.Println("  ✗ BlackHole 没有装上:", err)
				ok = false
			} else {
				fmt.Println("  ✓ 回环声卡 BlackHole 已安装")
			}
		}
	}
	if blackHoleInstalled() {
		fmt.Println(`    让声音同时进扬声器和 BlackHole：在打开的"音频 MIDI 设置"里点左下角 +，`)
		fmt.Println(`    选"创建多输出设备"，勾选你的扬声器和 BlackHole，再在 系统设置 → 声音 里把输出设为它。`)
		run("open", "-a", "Audio MIDI Setup")
	}
	fmt.Println(`  … 权限：在打开的 系统设置 → 隐私与安全性 里，给 remote（或你的终端）打开"屏幕录制"和"辅助功能"`)
	run("open", "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture")
	run("open", "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")
	return ok
}
