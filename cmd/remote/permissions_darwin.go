//go:build darwin

package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/xyt10/remote/internal/host"
)

// Exit codes of `remote check-permissions`.
const (
	noScreen = 1
	noInput  = 2
)

// checkPermissions answers for a new process what the running one cannot
// find out: whether the user has switched the permissions on by now. macOS
// counts a child process as part of the program that started it.
func checkPermissions() int {
	code := 0
	if !host.ScreenCaptureAllowed() {
		code |= noScreen
	}
	if !host.InputAllowed() {
		code |= noInput
	}
	return code
}

// askPermissions has macOS ask for the missing permissions, and starts the
// program afresh when the user has granted them, as they only count for a
// new process.
func askPermissions(ctx context.Context, input bool) {
	missing := checkPermissions()
	if !input {
		missing &^= noInput
	}
	if missing == 0 {
		return
	}
	if missing&noScreen != 0 {
		log.Print("host: 没有「屏幕录制」权限，看不到画面。请在 系统设置 → 隐私与安全性 → 屏幕录制（录屏与系统录音）里打开 Remote（从终端运行时是你的终端）")
	}
	if missing&noInput != 0 {
		log.Print("host: 没有「辅助功能」权限，不能操作键鼠。请在 系统设置 → 隐私与安全性 → 辅助功能 里打开 Remote（从终端运行时是你的终端）")
	}
	host.RequestPermissions(input)
	exe, err := os.Executable()
	if err != nil {
		return
	}
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			cmd := exec.Command(exe, "check-permissions")
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() < 0 {
				log.Printf("host: check permissions: %v", err)
				return
			}
			now := cmd.ProcessState.ExitCode()
			if now&missing == missing {
				continue // nothing new
			}
			log.Print("host: 权限有变化，重新启动以生效")
			if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
				log.Printf("host: restart: %v", err)
				return
			}
		}
	}()
}
