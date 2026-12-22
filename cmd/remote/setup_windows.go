//go:build windows

package main

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/bundle"
	"github.com/xyt10/remote/internal/host"
)

func setupPlatform() bool {
	if host.GamepadDriverInstalled() {
		fmt.Println("  ✓ 手柄驱动 ViGEmBus 已安装")
		return true
	}
	p, err := bundle.Path(bundle.ViGEmBus)
	if errors.Is(err, bundle.ErrNotBundled) {
		fmt.Println("  ✗ 没有手柄驱动 ViGEmBus：这个版本没有内置，请从 https://github.com/nefarius/ViGEmBus/releases 下载安装（不用手柄可以忽略）")
		return false
	}
	if err != nil {
		fmt.Println("  ✗ 手柄驱动安装包解压失败:", err)
		return false
	}
	if elevated() {
		fmt.Println("  … 安装手柄驱动 ViGEmBus")
	} else {
		fmt.Println("  … 安装手柄驱动 ViGEmBus：请在弹出的管理员确认里点\"是\"")
	}
	code, err := runElevated(p, "/exenoui /qn /norestart")
	if err != nil {
		fmt.Println("  ✗ 没能运行安装程序:", err)
		return false
	}
	for i := 0; i < 20 && !host.GamepadDriverInstalled(); i++ {
		time.Sleep(500 * time.Millisecond) // Windows is still starting the device
	}
	if !host.GamepadDriverInstalled() {
		fmt.Printf("  ✗ 手柄驱动没有装上（安装程序退出码 %d）；不用手柄可以忽略，也可以自己运行 %s\n", code, p)
		return false
	}
	fmt.Println("  ✓ 手柄驱动 ViGEmBus 已安装")
	return true
}

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       windows.Handle
}

var procShellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// runElevated starts a program with administrator rights (the UAC prompt)
// and waits for it to finish.
func runElevated(file, params string) (uint32, error) {
	const seeMaskNoCloseProcess = 0x40
	info := shellExecuteInfo{
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       windows.StringToUTF16Ptr("runas"),
		lpFile:       windows.StringToUTF16Ptr(file),
		lpParameters: windows.StringToUTF16Ptr(params),
		nShow:        windows.SW_SHOWNORMAL,
	}
	info.cbSize = uint32(unsafe.Sizeof(info))
	if r, _, err := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); r == 0 {
		return 0, err
	}
	if info.hProcess == 0 {
		return 0, nil
	}
	defer windows.CloseHandle(info.hProcess)
	windows.WaitForSingleObject(info.hProcess, windows.INFINITE)
	var code uint32
	windows.GetExitCodeProcess(info.hProcess, &code)
	return code, nil
}
