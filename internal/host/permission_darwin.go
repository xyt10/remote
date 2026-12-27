//go:build darwin

package host

import (
	"runtime"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS lets a program record the screen and control the computer only
// after the user switched it on in System Settings > Privacy & Security.
// The answers below are fixed for the life of a process: after the user
// changes the setting, only a new process sees it.

func screenCaptureFunc(name string) func() bool {
	if loadCG() != nil {
		return nil
	}
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil
	}
	sym, err := purego.Dlsym(cg, name)
	if err != nil {
		return nil // before macOS 10.15 there was no such permission
	}
	var f func() bool
	purego.RegisterFunc(&f, sym)
	return f
}

// ScreenCaptureAllowed reports the Screen Recording permission.
func ScreenCaptureAllowed() bool {
	f := screenCaptureFunc("CGPreflightScreenCaptureAccess")
	return f == nil || f()
}

// InputAllowed reports the Accessibility permission.
func InputAllowed() bool { return loadCG() == nil && axIsProcessTrusted() }

// RequestPermissions makes macOS ask the user for what is missing, and puts
// this program in the lists in System Settings.
func RequestPermissions(input bool) {
	if !ScreenCaptureAllowed() {
		if f := screenCaptureFunc("CGRequestScreenCaptureAccess"); f != nil {
			f()
		}
	}
	if input && !InputAllowed() && loadAppKit() == nil {
		as, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			return
		}
		sym, err := purego.Dlsym(as, "kAXTrustedCheckOptionPrompt")
		if err != nil {
			return
		}
		runtime.LockOSThread() // a pool belongs to its thread
		defer runtime.UnlockOSThread()
		pool := autoreleasePush()
		defer autoreleasePop(pool)
		var trusted func(options objc.ID) bool
		purego.RegisterLibFunc(&trusted, as, "AXIsProcessTrustedWithOptions")
		key := **(**objc.ID)(ptrTo(&sym)) // the symbol is a CFStringRef variable
		yes := objc.ID(objc.GetClass("NSNumber")).Send(sel("numberWithBool:"), true)
		trusted(objc.ID(objc.GetClass("NSDictionary")).Send(sel("dictionaryWithObject:forKey:"), yes, key))
	}
}
