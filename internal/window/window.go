// Package window shows our own local pages in a window of the program, so
// that nobody needs a browser for it. The window is drawn by a part of the
// system: WebView2 on Windows, WKWebView on macOS.
package window

import (
	_ "embed"
	"errors"
)

// ErrUnsupported: this computer has nothing to draw the window with.
var ErrUnsupported = errors.New("no window of our own here")

// Options describe a window.
type Options struct {
	URL     string
	Title   string
	DataDir string       // for what the pages save; used on Windows
	Ready   func()       // called when the page is there
	OpenURL func(string) // opens an address that is not ours
	Close   <-chan struct{}
}

//go:embed icon.png
var iconPNG []byte
