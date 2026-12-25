package window

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type nsRect struct{ X, Y, W, H float64 }

func sel(name string) objc.SEL { return objc.RegisterName(name) }
func class(name string) objc.ID {
	return objc.ID(objc.GetClass(name))
}
func str(s string) objc.ID {
	return class("NSString").Send(sel("stringWithUTF8String:"), s)
}
func goStr(s objc.ID) string {
	if s == 0 {
		return ""
	}
	return objc.Send[string](s, sel("UTF8String"))
}
func has(o objc.ID, s string) bool {
	return objc.Send[bool](o, sel("respondsToSelector:"), sel(s))
}

// callBlock runs a completion handler the system gave us: the code of a block
// is its third word.
func callBlock(block uintptr, args ...uintptr) {
	code := *(*uintptr)(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&block)), 16))
	purego.SyscallN(code, append([]uintptr{block}, args...)...)
}

// pageScript gives the page the clipboard. WebKit only lets a page have it
// right after a click; this window shows nothing but our own pages.
const pageScript = `(() => {
  const call = (...m) => webkit.messageHandlers.remote.postMessage(m);
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
    readText: () => call('read'), writeText: (t) => call('write', String(t)).then(() => {}) } });
  const old = navigator.permissions;
  Object.defineProperty(navigator, 'permissions', { configurable: true, value: {
    query: (d) => d && d.name === 'clipboard-read' ? Promise.resolve({ state: 'granted' }) : old ? old.query(d) : Promise.reject(new TypeError('unknown')) } });
})()`

type view struct {
	o        Options
	app      objc.ID
	win, web objc.ID
	ready    bool
	err      error

	clipCount int64 // the clipboard is only read again when it has changed
	clipText  string
	downloads map[objc.ID]string // where they go
}

// Run shows the window until it is closed. It has to be called from the main
// goroutine, locked to the main thread. Closing the window ends the process.
func Run(o Options) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("window: %v", r)
		}
	}()
	const rtld = purego.RTLD_NOW | purego.RTLD_GLOBAL
	for _, f := range []string{"AppKit", "WebKit"} {
		if _, err := purego.Dlopen("/System/Library/Frameworks/"+f+".framework/"+f, rtld); err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
	}
	if objc.GetClass("WKWebView") == 0 {
		return ErrUnsupported
	}
	class("NSAutoreleasePool").Send(sel("new"))
	v := &view{o: o, clipCount: -1, downloads: map[objc.ID]string{}}
	delegate, err := v.delegate()
	if err != nil {
		return err
	}
	v.app = class("NSApplication").Send(sel("sharedApplication"))
	const regular = 0 // in the Dock, though the host's bundle is not
	v.app.Send(sel("setActivationPolicy:"), regular)
	v.app.Send(sel("setDelegate:"), delegate)
	data := class("NSData").Send(sel("dataWithBytes:length:"), uintptr(unsafe.Pointer(&iconPNG[0])), uint64(len(iconPNG)))
	if img := class("NSImage").Send(sel("alloc")).Send(sel("initWithData:"), data); img != 0 {
		v.app.Send(sel("setApplicationIconImage:"), img)
	}
	v.app.Send(sel("setMainMenu:"), menu(o.Title))

	v.open(delegate)
	if o.Close != nil {
		go func() {
			<-o.Close
			v.app.Send(sel("performSelectorOnMainThread:withObject:waitUntilDone:"), sel("terminate:"), objc.ID(0), false)
		}()
	}
	v.app.Send(sel("activateIgnoringOtherApps:"), true)
	v.app.Send(sel("run"))
	return v.err
}

func (v *view) open(delegate objc.ID) {
	cfg := class("WKWebViewConfiguration").Send(sel("new"))
	if has(cfg, "setMediaTypesRequiringUserActionForPlayback:") {
		cfg.Send(sel("setMediaTypesRequiringUserActionForPlayback:"), uint64(0)) // sound without a click
	}
	if prefs := cfg.Send(sel("preferences")); has(prefs, "setElementFullscreenEnabled:") {
		prefs.Send(sel("setElementFullscreenEnabled:"), true)
	}
	content := cfg.Send(sel("userContentController"))
	if has(content, "addScriptMessageHandlerWithReply:contentWorld:name:") {
		content.Send(sel("addScriptMessageHandlerWithReply:contentWorld:name:"), delegate, class("WKContentWorld").Send(sel("pageWorld")), str("remote"))
		const atStart = 0
		content.Send(sel("addUserScript:"), class("WKUserScript").Send(sel("alloc")).
			Send(sel("initWithSource:injectionTime:forMainFrameOnly:"), str(pageScript), atStart, true))
	}

	w, h := 1280.0, 820.0
	if s := class("NSScreen").Send(sel("mainScreen")); s != 0 {
		f := objc.Send[nsRect](s, sel("visibleFrame"))
		w, h = min(w, f.W), min(h, f.H-30)
	}
	const (
		style    = 1 | 2 | 4 | 8 // title, close, minimize, resize
		buffered = 2
		canFull  = 1 << 7
	)
	v.win = class("NSWindow").Send(sel("alloc")).Send(sel("initWithContentRect:styleMask:backing:defer:"), nsRect{0, 0, w, h}, uint64(style), uint64(buffered), false)
	v.win.Send(sel("setReleasedWhenClosed:"), false)
	v.win.Send(sel("setTitle:"), str(v.o.Title))
	v.win.Send(sel("setCollectionBehavior:"), uint64(canFull))
	v.win.Send(sel("setDelegate:"), delegate)
	v.win.Send(sel("center"))
	v.win.Send(sel("setFrameAutosaveName:"), str("RemoteWindow"))

	v.web = class("WKWebView").Send(sel("alloc")).Send(sel("initWithFrame:configuration:"), nsRect{0, 0, w, h}, cfg)
	v.web.Send(sel("setUIDelegate:"), delegate)
	v.web.Send(sel("setNavigationDelegate:"), delegate)
	v.win.Send(sel("setContentView:"), v.web)
	v.win.Send(sel("makeFirstResponder:"), v.web)
	v.win.Send(sel("makeKeyAndOrderFront:"), objc.ID(0))
	req := class("NSURLRequest").Send(sel("requestWithURL:"), class("NSURL").Send(sel("URLWithString:"), str(v.o.URL)))
	v.web.Send(sel("loadRequest:"), req)
}

// menu is the menu bar. The usual shortcuts work through it; keys go to the
// page first, so a stream still gets them all.
func menu(title string) objc.ID {
	const cmd, shift, ctrl = 1 << 20, 1 << 17, 1 << 18
	bar := class("NSMenu").Send(sel("new"))
	sub := func(name string, items ...[]any) {
		m := class("NSMenu").Send(sel("alloc")).Send(sel("initWithTitle:"), str(name))
		for _, it := range items {
			if it == nil {
				m.Send(sel("addItem:"), class("NSMenuItem").Send(sel("separatorItem")))
				continue
			}
			i := m.Send(sel("addItemWithTitle:action:keyEquivalent:"), str(it[0].(string)), sel(it[1].(string)), str(it[2].(string)))
			i.Send(sel("setKeyEquivalentModifierMask:"), uint64(it[3].(int)))
		}
		top := class("NSMenuItem").Send(sel("new"))
		top.Send(sel("setSubmenu:"), m)
		bar.Send(sel("addItem:"), top)
	}
	sub(title, []any{"隐藏 " + title, "hide:", "h", cmd}, []any{"全部显示", "unhideAllApplications:", "", 0}, nil,
		[]any{"退出 " + title, "terminate:", "q", cmd})
	sub("编辑", []any{"撤销", "undo:", "z", cmd}, []any{"重做", "redo:", "z", cmd | shift}, nil,
		[]any{"剪切", "cut:", "x", cmd}, []any{"拷贝", "copy:", "c", cmd}, []any{"粘贴", "paste:", "v", cmd}, []any{"全选", "selectAll:", "a", cmd})
	sub("窗口", []any{"最小化", "performMiniaturize:", "m", cmd}, []any{"关闭", "performClose:", "w", cmd},
		[]any{"全屏幕", "toggleFullScreen:", "f", cmd | ctrl})
	return bar
}

func (v *view) fail(err error) {
	v.err = err
	v.app.Send(sel("stop:"), objc.ID(0))
	// The loop looks at that after the next event only.
	const appDefined = 15
	ev := class("NSEvent").Send(sel("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
		uint64(appDefined), struct{ X, Y float64 }{}, uint64(0), float64(0), int64(0), objc.ID(0), int16(0), int64(0), int64(0))
	v.app.Send(sel("postEvent:atStart:"), ev, true)
}

// delegate makes the object that the application, the window and the web
// view report to.
func (v *view) delegate() (objc.ID, error) {
	type (
		id  = objc.ID
		cmd = objc.SEL
	)
	failed := func(_ id, _ cmd, _, _, e id) {
		if !v.ready { // later it may be a download, which is no page either
			v.fail(errors.New(goStr(e.Send(sel("localizedDescription")))))
		}
	}
	becameDownload := func(self id, _ cmd, _, _, d id) { d.Send(sel("setDelegate:"), self) }
	c, err := objc.RegisterClass("RemoteWindowDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: sel("applicationShouldTerminateAfterLastWindowClosed:"), Fn: func(id, cmd, id) bool { return true }},
		{Cmd: sel("applicationSupportsSecureRestorableState:"), Fn: func(id, cmd, id) bool { return true }},

		{Cmd: sel("webView:didFinishNavigation:"), Fn: func(_ id, _ cmd, web, _ id) {
			if t := web.Send(sel("title")); goStr(t) != "" {
				v.win.Send(sel("setTitle:"), t)
			}
			if !v.ready {
				v.ready = true
				if v.o.Ready != nil {
					v.o.Ready()
				}
			}
		}},
		{Cmd: sel("webView:didFailProvisionalNavigation:withError:"), Fn: failed},
		{Cmd: sel("webViewWebContentProcessDidTerminate:"), Fn: func(_ id, _ cmd, web id) { web.Send(sel("reload")) }},

		// Links to other places open in the browser.
		{Cmd: sel("webView:createWebViewWithConfiguration:forNavigationAction:windowFeatures:"), Fn: func(_ id, _ cmd, _, _, action, _ id) id {
			u := goStr(action.Send(sel("request")).Send(sel("URL")).Send(sel("absoluteString")))
			if v.o.OpenURL != nil && (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) {
				v.o.OpenURL(u)
			}
			return 0
		}},

		// Choosing files to upload.
		{Cmd: sel("webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:"), Fn: func(_ id, _ cmd, _, params, _ id, done uintptr) {
			p := class("NSOpenPanel").Send(sel("openPanel"))
			p.Send(sel("setAllowsMultipleSelection:"), objc.Send[bool](params, sel("allowsMultipleSelection")))
			const ok = 1
			if objc.Send[int64](p, sel("runModal")) == ok {
				callBlock(done, uintptr(p.Send(sel("URLs"))))
			} else {
				callBlock(done, 0)
			}
		}},

		// Downloads go to the downloads folder, as in a browser.
		{Cmd: sel("webView:decidePolicyForNavigationAction:decisionHandler:"), Fn: func(_ id, _ cmd, _, action id, done uintptr) {
			const cancel, allow, download = 0, 1, 2
			if u := goStr(action.Send(sel("request")).Send(sel("URL")).Send(sel("absoluteString"))); !strings.HasPrefix(u, Local) && action.Send(sel("targetFrame")) != 0 {
				callBlock(done, cancel) // without a frame it is a new window, see above
			} else if has(action, "shouldPerformDownload") && objc.Send[bool](action, sel("shouldPerformDownload")) {
				callBlock(done, download)
			} else {
				callBlock(done, allow)
			}
		}},
		{Cmd: sel("webView:navigationAction:didBecomeDownload:"), Fn: becameDownload},
		{Cmd: sel("webView:navigationResponse:didBecomeDownload:"), Fn: becameDownload},
		{Cmd: sel("download:decideDestinationUsingResponse:suggestedFilename:completionHandler:"), Fn: func(_ id, _ cmd, d, _, name id, done uintptr) {
			path, err := downloadPath(goStr(name), slices.Collect(maps.Values(v.downloads)))
			if err != nil {
				v.toast("下载失败：" + err.Error())
				callBlock(done, 0)
				return
			}
			v.downloads[d] = path
			callBlock(done, uintptr(class("NSURL").Send(sel("fileURLWithPath:"), str(path))))
		}},
		{Cmd: sel("downloadDidFinish:"), Fn: func(_ id, _ cmd, d id) {
			v.toast("已下载到“下载”文件夹：" + filepath.Base(v.downloads[d]))
			delete(v.downloads, d)
		}},
		{Cmd: sel("download:didFailWithError:resumeData:"), Fn: func(_ id, _ cmd, d, e, _ id) {
			v.toast("下载失败：" + goStr(e.Send(sel("localizedDescription"))))
			delete(v.downloads, d)
		}},

		// The mouse for games stays inside the picture. WebKit asks through
		// this method only; without it the page is told no.
		{Cmd: sel("_webViewDidRequestPointerLock:completionHandler:"), Fn: func(_ id, _ cmd, _ id, done uintptr) { callBlock(done, 1) }},
		{Cmd: sel("_webViewDidLosePointerLock:"), Fn: func(id, cmd, id) {}},

		{Cmd: sel("userContentController:didReceiveScriptMessage:replyHandler:"), Fn: func(_ id, _ cmd, _, msg id, done uintptr) {
			var args []string
			body := msg.Send(sel("body"))
			for i := range objc.Send[uint64](body, sel("count")) {
				args = append(args, goStr(body.Send(sel("objectAtIndex:"), i)))
			}
			callBlock(done, uintptr(v.message(args)), 0)
		}},
	})
	if err != nil {
		return 0, err
	}
	return objc.ID(c).Send(sel("new")), nil
}

// message answers pageScript.
func (v *view) message(args []string) objc.ID {
	pb := class("NSPasteboard").Send(sel("generalPasteboard"))
	text := str("public.utf8-plain-text")
	switch {
	case len(args) == 1 && args[0] == "read":
		if n := objc.Send[int64](pb, sel("changeCount")); n != v.clipCount {
			v.clipCount, v.clipText = n, goStr(pb.Send(sel("stringForType:"), text))
		}
		return str(v.clipText)
	case len(args) == 2 && args[0] == "write":
		pb.Send(sel("clearContents"))
		pb.Send(sel("setString:forType:"), str(args[1]), text)
	}
	return str("")
}

func (v *view) toast(s string) {
	v.web.Send(sel("evaluateJavaScript:completionHandler:"), str("dispatchEvent(new CustomEvent('remote-toast', { detail: "+jsString(s)+" }))"), uintptr(0))
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// downloadPath finds a free name in the downloads folder. The running
// downloads count as well: WebKit makes the file later, and wants to find none.
func downloadPath(name string, running []string) (string, error) {
	name = strings.TrimLeft(strings.Map(func(r rune) rune {
		if r == '/' || r == ':' || r < ' ' {
			return '_'
		}
		return r
	}, name), ".")
	if name == "" {
		name = "download"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Downloads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	for i := 1; ; i++ {
		path := filepath.Join(dir, name)
		if i > 1 {
			path = filepath.Join(dir, fmt.Sprintf("%s %d%s", strings.TrimSuffix(name, ext), i, ext))
		}
		if slices.Contains(running, path) {
			continue
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
}
