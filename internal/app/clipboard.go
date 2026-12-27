//go:build windows || darwin || desktop

package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"github.com/xyt10/remote/internal/client"
	"github.com/xyt10/remote/internal/clip"
	"github.com/xyt10/remote/internal/host"
	"github.com/xyt10/remote/internal/stream"
)

// The clipboards of this computer and of the one on the screen hold the
// same: text, a picture, or files, which are copied to a folder for
// temporary files on the other side.

// autoClip is how much is carried over without being asked for.
const autoClip = 50 << 20

type viewClipboard struct {
	last string // clip.Content.ID of what both have
	seq  uint64
	at   time.Time
	busy bool // being read
	stop context.CancelFunc
	big  *menuItem // what was too much to be carried over at once
}

// reset is for a new session. A picture or files that made it to the other
// side in the last one do not go there again.
func (c *viewClipboard) reset() {
	old := *c
	c.end()
	*c = viewClipboard{}
	if strings.HasPrefix(old.last, "\x00") {
		c.last, c.seq = old.last, old.seq
	}
}

func (c *viewClipboard) end() {
	if c.stop != nil {
		c.stop()
	}
}

// rich is this computer's clipboard for more than text, if the host has one,
// too.
func (v *view) rich() host.RichClipboard {
	if !v.features[stream.FeatureClipData] {
		return nil
	}
	return host.Rich(v.a.clip)
}

func (v *view) syncClipboard(now time.Time) {
	c, k := v.a.clip, &v.clip
	if c == nil || v.sess == nil || !v.features[stream.FeatureClipboard] || k.busy || now.Sub(k.at) < 700*time.Millisecond || !ebiten.IsFocused() {
		return
	}
	k.at = now
	seq := c.Seq()
	if seq != 0 && seq == k.seq {
		return
	}
	k.busy = true
	rich, sess := v.rich(), v.sess
	go func() { // reading may wait for the program that owns it
		var what clip.Content
		var err error
		if rich != nil {
			what, err = rich.ReadContent()
		} else {
			what.Text, err = c.Read()
		}
		what.Text = strings.ReplaceAll(what.Text, "\r\n", "\n")
		id := what.ID()
		v.a.post(func() {
			k.busy = false
			if v.sess != sess || seq != 0 && seq != c.Seq() { // changed meanwhile: next time
				return
			}
			k.seq = seq
			if err != nil || id == "" || id == k.last {
				return
			}
			k.last, k.big = id, nil
			if what.Kind() == "" {
				sess.Clipboard(what.Text)
				return
			}
			v.sendClip(what)
		})
	}()
}

func (v *view) gotClipboard(text string) {
	if v.a.clip == nil || text == v.clip.last {
		return
	}
	v.clip.last, v.clip.big = text, nil
	go v.a.clip.Write(text)
}

// clipName says what it is, for people.
func clipName(kind string, count int) string {
	if kind == stream.ClipImage {
		return "图片"
	}
	return fmt.Sprintf("%d 个文件", count)
}

// carry runs one transfer; a newer one takes its place.
func (v *view) carry(say string, size int64, f func(ctx context.Context, moved func(int)) error, then func()) {
	k := &v.clip
	if k.stop != nil {
		k.stop()
	}
	ctx, cancel := context.WithCancel(v.a.ctx)
	k.stop = cancel
	go func() {
		defer cancel()
		p := &progress{a: v.a, size: size, say: say, last: time.Now().Add(time.Second)} // silent if it is quick
		err := f(ctx, p.note)
		stopped := ctx.Err() != nil
		v.a.post(func() {
			switch {
			case stopped:
			case err != nil:
				v.a.toast(say+"，没有成功："+explain(err.Error()), 6*time.Second)
			case then != nil:
				then()
			}
		})
	}()
}

func (v *view) sendClip(what clip.Content) {
	go func() {
		set, err := clip.Pack(what)
		v.a.post(func() {
			if err != nil {
				v.a.toast("剪贴板里的文件传不过去："+explain(err.Error()), 6*time.Second)
				return
			}
			name := clipName(set.Kind, set.Count)
			do := func() {
				v.clip.big = nil
				v.carry("正在把剪贴板里的"+name+"传过去", set.Size, func(ctx context.Context, moved func(int)) error {
					return v.a.cl.PutClip(ctx, v.key, set, moved)
				}, func() {
					if set.Kind == stream.ClipFiles {
						v.a.toast(name+"已经在对方的剪贴板里，可以粘贴了", 3*time.Second)
					}
				})
			}
			if set.Size <= autoClip {
				do()
				return
			}
			v.tooBig("把剪贴板里的"+name+"传过去", set.Size, do)
		})
	}()
}

func (v *view) tooBig(what string, size int64, do func()) {
	v.clip.big = &menuItem{label: what + "（" + sizeText(size) + "）", do: do}
	v.a.toast("剪贴板里的文件有 "+sizeText(size)+"，没有自动传。要传的话，在“操作”里点一下。", 6*time.Second)
}

func (v *view) gotClip(n *client.ClipNews) {
	rich := v.rich()
	if rich == nil {
		return
	}
	name := clipName(n.Kind, n.Count)
	do := func() {
		v.clip.big = nil
		var got clip.Content
		var id string
		v.carry("正在取对方剪贴板里的"+name, n.Size, func(ctx context.Context, moved func(int)) (err error) {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			got, err = v.a.cl.GetClip(ctx, v.key, n, clip.Dir(home), moved)
			id = got.ID()
			return err
		}, func() {
			v.clip.last = id // before it is there, so that it is not sent back
			go func() {
				err := rich.WriteContent(got)
				v.a.post(func() {
					if err != nil {
						v.a.toast("没能放进剪贴板："+err.Error(), 6*time.Second)
					} else if n.Kind == stream.ClipFiles {
						v.a.toast(name+"已经在这台电脑的剪贴板里，可以粘贴了", 3*time.Second)
					}
				})
			}()
		})
	}
	if n.Size <= autoClip {
		do()
		return
	}
	v.tooBig("取回对方剪贴板里的"+name, n.Size, do)
}
