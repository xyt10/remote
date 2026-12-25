package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/window"
)

// The pages are shown in a window of our own. It lives in a process of its
// own (`remote window`): on a Mac a window needs the main thread, and what
// goes wrong in it does not end a host or a client.

const windowReady = "window ready"

func init() {
	// Before anything else runs: the main goroutine stays on the main thread.
	if len(os.Args) > 1 && os.Args[1] == "window" {
		runtime.LockOSThread()
	}
}

func runWindow(args []string) error {
	fs := flag.NewFlagSet("window", flag.ExitOnError)
	fs.Parse(args)
	if !strings.HasPrefix(fs.Arg(0), window.Local) {
		return errors.New("usage: remote window http://127.0.0.1:PORT/")
	}
	signal.Reset() // there is nothing to wind up here
	// The program that opened the window is gone when the input ends.
	gone := make(chan struct{})
	go func() { io.Copy(io.Discard, os.Stdin); close(gone) }()
	return window.Run(window.Options{
		URL: fs.Arg(0), Title: "Remote", DataDir: filepath.Join(defaultStateDir("window"), "webview"),
		Ready:   func() { fmt.Println(windowReady) },
		OpenURL: openBrowser, Close: gone,
	})
}

// openPage shows one of our pages: in our own window, else in one of a
// browser without its bars, else in a browser tab. It returns true when a
// window was there and has been closed.
func openPage(ctx context.Context, url string, browser bool) bool {
	if !browser {
		if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && ownWindow(ctx, url) {
			return true
		}
		if opened, closed := appWindow(ctx, url); opened {
			return closed
		}
	}
	if ctx.Err() == nil {
		fmt.Println("在浏览器里打开：", url)
		openBrowser(url)
	}
	return false
}

// ownWindow returns when the window is closed; false if there was none.
func ownWindow(ctx context.Context, url string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	cmd := exec.Command(exe, "window", url)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return false
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	noConsole(cmd)
	if err := cmd.Start(); err != nil {
		log.Printf("window: %v", err)
		return false
	}
	allowFront(cmd.Process.Pid)
	stop := context.AfterFunc(ctx, func() { in.Close() }) // the window closes itself
	defer stop()
	late := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
	defer late.Stop()
	ready := false
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if sc.Text() == windowReady && late.Stop() {
			ready = true
			fmt.Println("窗口已打开，关掉它程序就会退出。")
		}
	}
	err = cmd.Wait()
	if ready || err == nil || ctx.Err() != nil {
		return true
	}
	log.Printf("window: %v %s", err, strings.TrimSpace(stderr.String()))
	return false
}

// appWindow uses an installed browser of the Chromium family: it can show a
// page in a window without tabs and bars. It returns when that is closed, or
// at once if a browser that was running already has taken the page over.
func appWindow(ctx context.Context, url string) (opened, closed bool) {
	for _, name := range appBrowsers() {
		exe, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// With a profile of its own the process lasts as long as the window.
		cmd := exec.CommandContext(ctx, exe, "--app="+url, "--no-first-run", "--no-default-browser-check",
			"--autoplay-policy=no-user-gesture-required", "--window-size=1280,820",
			"--user-data-dir="+filepath.Join(defaultStateDir("window"), "browser"))
		start := time.Now()
		if err := cmd.Start(); err != nil {
			continue
		}
		err = cmd.Wait()
		lasted := time.Since(start) > 3*time.Second
		if ctx.Err() != nil || err == nil || lasted {
			return true, lasted
		}
		log.Printf("window: %s: %v", exe, err)
	}
	return false, false
}
