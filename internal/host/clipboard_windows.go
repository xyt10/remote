//go:build windows

package host

import (
	"bytes"
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xyt10/remote/internal/clip"
)

var (
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")

	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormat    = user32.NewProc("RegisterClipboardFormatW")
	procDragQueryFile              = windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")

	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15
	gmemMoveable  = 0x0002
)

type winClipboard struct{}

func newClipboard() Clipboard { return winClipboard{} }

func (winClipboard) Seq() uint64 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint64(r) + 1 // never 0, which means "no counter"
}

// open opens the clipboard on the calling (locked) thread, retrying while
// another program holds it.
func openClipboard() error {
	for i := 0; i < 20; i++ {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("clipboard is busy")
}

// ptr turns a pointer returned by the system into a Go pointer.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func (winClipboard) Read() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboard(); err != nil {
		return "", err
	}
	defer procCloseClipboard.Call()
	return readText()
}

// readText needs the clipboard open.
func readText() (string, error) {
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", nil // no text on the clipboard
	}
	size, _, _ := procGlobalSize.Call(h)
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return "", nil
	}
	defer procGlobalUnlock.Call(h)
	n := min(int(size/2), MaxClipboard+1)
	u := unsafe.Slice((*uint16)(ptr(p)), n)
	for i, c := range u {
		if c == 0 {
			u = u[:i]
			break
		}
	}
	return string(utf16.Decode(u)), nil
}

// formatPNG is the format that browsers and Office use for pictures with
// transparency. Most programs know only CF_DIB.
var formatPNG = sync.OnceValue(func() uintptr { return registerFormat("PNG") })

func registerFormat(name string) uintptr {
	p, _ := windows.UTF16PtrFromString(name)
	r, _, _ := procRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
	return r
}

func hasFormat(f uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(f)
	return r != 0
}

func (winClipboard) ReadContent() (c clip.Content, err error) {
	dib, err := readContent(&c)
	if err == nil && dib != nil {
		c.Image, err = dibToPNG(dib)
	}
	return c, err
}

// readContent leaves the work on a DIB for when the clipboard is closed.
func readContent(c *clip.Content) (dib []byte, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboard(); err != nil {
		return nil, err
	}
	defer procCloseClipboard.Call()
	switch {
	case hasFormat(cfHDrop):
		h, _, _ := procGetClipboardData.Call(cfHDrop)
		if h == 0 {
			return nil, nil
		}
		n, _, _ := procDragQueryFile.Call(h, 0xFFFFFFFF, 0, 0)
		for i := range min(n, 10000) {
			size, _, _ := procDragQueryFile.Call(h, i, 0, 0)
			buf := make([]uint16, size+1)
			procDragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), size+1)
			c.Files = append(c.Files, windows.UTF16ToString(buf))
		}
	case hasFormat(cfUnicodeText):
		c.Text, err = readText()
		return nil, err
	case hasFormat(formatPNG()):
		c.Image = readBytes(formatPNG())
	case hasFormat(cfDIB):
		return readBytes(cfDIB), nil
	}
	return nil, nil
}

// readBytes copies what the open clipboard has in a format.
func readBytes(format uintptr) []byte {
	h, _, _ := procGetClipboardData.Call(format)
	if h == 0 {
		return nil
	}
	size, _, _ := procGlobalSize.Call(h)
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 || size == 0 || size > 1<<29 {
		return nil
	}
	defer procGlobalUnlock.Call(h)
	return bytes.Clone(unsafe.Slice((*byte)(ptr(p)), int(size)))
}

func (winClipboard) WriteContent(c clip.Content) error {
	le := binary.LittleEndian
	switch {
	case len(c.Files) > 0:
		// DROPFILES: where the names start, a point, two flags (wide
		// characters), then the names, each and all ended by a zero.
		b := make([]byte, 20)
		le.PutUint32(b, 20)
		le.PutUint32(b[16:], 1)
		for _, f := range c.Files {
			for _, u := range append(utf16.Encode([]rune(f)), 0) {
				b = le.AppendUint16(b, u)
			}
		}
		b = append(b, 0, 0)
		return writeFormats(format{cfHDrop, b}, format{registerFormat("Preferred DropEffect"), []byte{1, 0, 0, 0}}) // copy, not move
	case len(c.Image) > 0:
		dib, err := pngToDIB(c.Image)
		if err != nil {
			return err
		}
		return writeFormats(format{formatPNG(), c.Image}, format{cfDIB, dib})
	}
	return winClipboard{}.Write(c.Text)
}

func (winClipboard) Write(text string) error {
	text = strings.ReplaceAll(normalizeNewlines(text), "\n", "\r\n")
	var b []byte
	for _, u := range append(utf16.Encode([]rune(text)), 0) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return writeFormats(format{cfUnicodeText, b})
}

type format struct {
	id   uintptr
	data []byte
}

// writeFormats replaces what is on the clipboard.
func writeFormats(fs ...format) error {
	var hs []uintptr
	defer func() {
		for _, h := range hs { // those that are still ours
			procGlobalFree.Call(h)
		}
	}()
	for _, f := range fs {
		h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(f.data)))
		if h == 0 {
			return errors.New("out of memory")
		}
		hs = append(hs, h)
		p, _, _ := procGlobalLock.Call(h)
		if p == 0 {
			return errors.New("GlobalLock failed")
		}
		copy(unsafe.Slice((*byte)(ptr(p)), len(f.data)), f.data)
		procGlobalUnlock.Call(h)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboard(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	for _, f := range fs {
		if r, _, err := procSetClipboardData.Call(f.id, hs[0]); r == 0 {
			return err
		}
		hs = hs[1:] // the system's now
	}
	return nil
}
