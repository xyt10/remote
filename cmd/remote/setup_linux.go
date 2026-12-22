//go:build linux

package main

import (
	"fmt"
	"os"
)

const uinputRule = `KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"`

func uinputWritable() bool {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// setupPlatform gives the logged-in user access to /dev/uinput (keyboard,
// mouse and gamepad injection) with a udev rule, like Steam does.
func setupPlatform() bool {
	if uinputWritable() {
		fmt.Println("  ✓ 键鼠/手柄注入（/dev/uinput）可用")
		return true
	}
	if os.Geteuid() == 0 {
		fmt.Println("  … 允许当前登录用户使用 /dev/uinput")
	} else {
		fmt.Println("  … 允许当前登录用户使用 /dev/uinput（需要 sudo 密码）")
	}
	script := fmt.Sprintf(`set -e
mkdir -p /etc/udev/rules.d /etc/modules-load.d
echo '%s' > /etc/udev/rules.d/60-remote-uinput.rules
echo uinput > /etc/modules-load.d/remote-uinput.conf
modprobe uinput
udevadm control --reload-rules
udevadm trigger --subsystem-match=misc --sysname-match=uinput`, uinputRule)
	cmd := []string{"sh", "-c", script}
	if os.Geteuid() != 0 {
		cmd = append([]string{"sudo"}, cmd...)
	}
	if err := run(cmd[0], cmd[1:]...); err != nil || !uinputWritable() {
		fmt.Println("  ✗ 还不能使用 /dev/uinput。在本机图形界面登录后再试，或者执行 sudo setfacl -m u:$USER:rw /dev/uinput")
		return false
	}
	fmt.Println("  ✓ 键鼠/手柄注入（/dev/uinput）可用")
	return true
}
