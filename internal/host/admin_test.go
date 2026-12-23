package host

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/coord"
)

func TestStatusText(t *testing.T) {
	for in, want := range map[string]string{
		"idle": "可以被连接",
		"streaming to my (old) laptop (h264 60fps 20000kbps)": "my (old) laptop 正在远程控制这台电脑",
	} {
		if got := statusText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestAdminPage(t *testing.T) {
	page := func(pending []PendingPIN, clients []PairedClient) string {
		var b bytes.Buffer
		err := adminTmpl.Execute(&b, map[string]any{"Self": coord.Node{Name: "desk"}, "StatusText": statusText("idle"), "Pending": pending, "Clients": clients})
		if err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if p := page(nil, nil); !strings.Contains(p, "可以被连接") || !strings.Contains(p, "还没有") {
		t.Error(p)
	}
	p := page([]PendingPIN{{Name: "<b>laptop", PIN: "4821", Expires: time.Now()}}, []PairedClient{{Name: "phone", PairedAt: time.Now()}})
	if !strings.Contains(p, "4821") || !strings.Contains(p, "&lt;b&gt;laptop") || !strings.Contains(p, "phone") || !strings.Contains(p, "取消配对") {
		t.Error(p)
	}
}
