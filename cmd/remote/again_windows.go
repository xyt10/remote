package main

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/update"
)

// exitUpdated tells the service that its worker has replaced the program.
const exitUpdated = 75

// startAgain runs the program that has taken the place of this one, the same
// way. It returns only if that fails.
func startAgain() error {
	args := os.Args[1:]
	hidden := false
	switch args[0] {
	case "service-worker":
		os.Exit(exitUpdated)
	case "autostart":
		// By the task, so that it can also be stopped by it.
		args, hidden = []string{"restart-task", args[1], strconv.Itoa(os.Getpid())}, true
	case "start", "client":
		hidden = true
	}
	cmd := exec.Command(update.Program(), args...)
	if hidden {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	} else {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if !hidden || args[0] != "restart-task" {
		// Only a program that may put its window in front can pass this on.
		windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(uintptr(cmd.Process.Pid))
	}
	os.Exit(0)
	return nil
}

// runRestartTask starts the logon task of a role again once its program (the
// process given) has ended.
func runRestartTask(args []string) error {
	if len(args) != 2 {
		return errors.New("restart-task is run by the program itself")
	}
	pid, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil {
		return err
	}
	if p, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)); err == nil {
		windows.WaitForSingleObject(p, 30_000)
		windows.CloseHandle(p)
	}
	time.Sleep(2 * time.Second) // until the task counts as ended
	return system("schtasks.exe", "/Run", "/TN", taskName(args[0]))
}
