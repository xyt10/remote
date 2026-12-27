//go:build darwin

package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"github.com/xyt10/remote/internal/clip"
)

// macOS clipboard: pbpaste/pbcopy for the text, NSPasteboard's change
// counter to notice changes without running a process every poll.
type macClipboard struct{ env []string }

func newClipboard() Clipboard {
	// pbcopy/pbpaste use the locale's encoding; make sure it is UTF-8.
	return &macClipboard{env: append(os.Environ(), "LANG=en_US.UTF-8", "LC_CTYPE=UTF-8")}
}

func (c *macClipboard) Seq() uint64 {
	if loadAppKit() != nil || nsPasteboardClass == 0 {
		return 0
	}
	pb := msgSendPtr(nsPasteboardClass, selGeneralPB)
	if pb == 0 {
		return 0
	}
	return uint64(msgSendPtr(pb, selChangeCount)) + 1
}

func (c *macClipboard) Read() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbpaste", "-Prefer", "txt")
	cmd.Env = c.env
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: MaxClipboard + 1}
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func (c *macClipboard) Write(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbcopy")
	cmd.Env = c.env
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

// ReadContent and WriteContent use NSPasteboard itself.
func (c *macClipboard) ReadContent() (got clip.Content, err error) {
	if loadAppKit() != nil || nsPasteboardClass == 0 {
		got.Text, err = c.Read()
		return got, err
	}
	runtime.LockOSThread() // a pool belongs to its thread
	defer runtime.UnlockOSThread()
	pool := autoreleasePush()
	defer autoreleasePop(pool)
	pb := objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
	has := func(types ...string) string {
		return goString(pb.Send(sel("availableTypeFromArray:"), nsStrings(types...)))
	}
	switch {
	case has("public.file-url") != "":
		classes := objc.ID(objc.GetClass("NSArray")).Send(sel("arrayWithObject:"), objc.ID(objc.GetClass("NSURL")))
		urls := pb.Send(sel("readObjectsForClasses:options:"), classes, objc.ID(0))
		if urls == 0 {
			return got, nil
		}
		for i := range objc.Send[uint64](urls, sel("count")) {
			u := urls.Send(sel("objectAtIndex:"), i)
			if !objc.Send[bool](u, sel("isFileURL")) {
				continue
			}
			// Finder names files by number (file:///.file/id=...).
			if p := goString(u.Send(sel("filePathURL")).Send(sel("path"))); p != "" {
				got.Files = append(got.Files, p)
			}
		}
	case has("public.utf8-plain-text") != "":
		got.Text, err = c.Read()
	case has("public.png") != "":
		got.Image = goBytes(pb.Send(sel("dataForType:"), nsString("public.png")))
	case has("public.tiff") != "":
		tiff := pb.Send(sel("dataForType:"), nsString("public.tiff"))
		if tiff == 0 {
			return got, nil
		}
		rep := objc.ID(objc.GetClass("NSBitmapImageRep")).Send(sel("imageRepWithData:"), tiff)
		if rep == 0 {
			return got, nil
		}
		const nsBitmapImageFileTypePNG = 4
		got.Image = goBytes(rep.Send(sel("representationUsingType:properties:"), uint64(nsBitmapImageFileTypePNG), objc.ID(objc.GetClass("NSDictionary")).Send(sel("dictionary"))))
	}
	return got, err
}

func (c *macClipboard) WriteContent(v clip.Content) error {
	if v.Kind() == "" {
		return c.Write(v.Text)
	}
	if err := loadAppKit(); err != nil {
		return err
	}
	runtime.LockOSThread() // a pool belongs to its thread
	defer runtime.UnlockOSThread()
	pool := autoreleasePush()
	defer autoreleasePop(pool)
	pb := objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
	pb.Send(sel("clearContents"))
	var items objc.ID
	if len(v.Files) > 0 {
		items = objc.ID(objc.GetClass("NSMutableArray")).Send(sel("array"))
		for _, f := range v.Files {
			items.Send(sel("addObject:"), objc.ID(objc.GetClass("NSURL")).Send(sel("fileURLWithPath:"), nsString(f)))
		}
	} else {
		item := objc.ID(objc.GetClass("NSPasteboardItem")).Send(sel("new")).Send(sel("autorelease"))
		data := objc.ID(objc.GetClass("NSData")).Send(sel("dataWithBytes:length:"), unsafe.Pointer(&v.Image[0]), uint64(len(v.Image)))
		item.Send(sel("setData:forType:"), data, nsString("public.png"))
		if rep := objc.ID(objc.GetClass("NSBitmapImageRep")).Send(sel("imageRepWithData:"), data); rep != 0 {
			if tiff := rep.Send(sel("TIFFRepresentation")); tiff != 0 {
				item.Send(sel("setData:forType:"), tiff, nsString("public.tiff")) // for older programs
			}
		}
		items = objc.ID(objc.GetClass("NSArray")).Send(sel("arrayWithObject:"), item)
	}
	if !objc.Send[bool](pb, sel("writeObjects:"), items) {
		return errors.New("the pasteboard does not take it")
	}
	return nil
}

func nsString(s string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(sel("stringWithUTF8String:"), s)
}

func nsStrings(ss ...string) objc.ID {
	a := objc.ID(objc.GetClass("NSMutableArray")).Send(sel("array"))
	for _, s := range ss {
		a.Send(sel("addObject:"), nsString(s))
	}
	return a
}

func goString(s objc.ID) string {
	if s == 0 {
		return ""
	}
	return objc.Send[string](s, sel("UTF8String"))
}

func goBytes(data objc.ID) []byte {
	if data == 0 {
		return nil
	}
	n, p := objc.Send[uint64](data, sel("length")), objc.Send[unsafe.Pointer](data, sel("bytes"))
	if n == 0 || p == nil {
		return nil
	}
	return bytes.Clone(unsafe.Slice((*byte)(p), n))
}
