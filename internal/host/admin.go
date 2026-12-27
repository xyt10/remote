package host

import (
	"encoding/json"
	"html/template"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/ui"
)

// AdminHandler serves a small local page (like Sunshine's web UI) showing
// pairing PINs and paired clients. Bind it to localhost only.
func (h *Host) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/ui/", ui.Handler())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		adminTmpl.Execute(w, map[string]any{
			"Self":       h.node.Self(),
			"StatusText": StatusText(h.Status()),
			"Pending":    h.pairing.Pending(),
			"Clients":    h.pairing.Clients(),
		})
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"self": h.node.Self(), "status": h.Status(),
			"pending": h.pairing.Pending(), "clients": h.pairing.Clients(), "password": h.pairing.HasPassword(), "version": h.cfg.Version,
		})
	})
	mux.HandleFunc("/password", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !localRequest(r) || !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if err := h.SetPassword(r.FormValue("password")); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
	// The body may be a copy of the release, which saves a download: only a
	// published program is accepted.
	mux.HandleFunc("/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !localRequest(r) || !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var program io.Reader
		if r.ContentLength != 0 {
			program = r.Body
		}
		v, err := h.update(r.Context(), "this computer", program, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"updated": v})
	})
	mux.HandleFunc("/unpair", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !localRequest(r) || !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		k, err := key.ParsePublic(r.FormValue("key"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h.Unpair(k)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	return mux
}

// localRequest guards against DNS rebinding: only loopback host names.
func localRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// sameOrigin blocks cross-site form posts.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	return o == "" || strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://") == r.Host
}

// StatusText is Status for people.
func StatusText(s string) string {
	if name, ok := strings.CutPrefix(s, "streaming to "); ok {
		if i := strings.LastIndex(name, " ("); i > 0 {
			name = name[:i]
		}
		return name + " 正在远程控制这台电脑"
	}
	return "可以被连接"
}

var adminTmpl = template.Must(template.New("admin").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="3"><title>Remote 主机：{{.Self.Name}}</title>
<link rel="icon" href="/ui/icon.svg"><link rel="stylesheet" href="/ui/ui.css">
<style>
main{max-width:960px;margin:0 auto;padding:26px 28px 56px}
.two{display:grid;grid-template-columns:minmax(0,400px) minmax(0,1fr);gap:36px 48px;align-items:start;margin-top:40px}
@media (max-width:760px){.two{grid-template-columns:1fr}}
.glass{min-height:240px}
.pins{display:grid;gap:14px}.pins .pin{margin-top:6px}
ul{list-style:none;margin:14px 0 0;padding:0}
li{display:flex;align-items:center;justify-content:space-between;gap:16px;padding:13px 0;border-top:1.5px solid var(--line)}
li b{font-weight:600;overflow-wrap:anywhere}.when{font-size:13.5px}
.none{margin-top:8px}
</style></head><body><main>
<header class="top"><h1 class="brand"><img src="/ui/icon.svg" alt="">Remote</h1><div class="self">这台电脑的主机程序</div></header>
<div class="two">
<div class="monitor on"><div class="glass">
<div class="glass-top"><span>{{if .Pending}}请求配对{{else}}这台电脑{{end}}</span><span>{{.Self.IP}}</span></div>
{{if .Pending}}<div class="pins">{{range .Pending}}<div><div>在“{{.Name}}”上输入</div><div class="pin">{{.PIN}}</div><div class="glass-say">{{.Expires.Format "15:04:05"}} 前有效</div></div>{{end}}</div>
{{else}}<div><div class="glass-name">{{.Self.Name}}</div><div class="glass-say">{{.StatusText}}</div></div>{{end}}
</div></div>
<section><h2>已配对的设备</h2>
{{if .Clients}}<ul>{{range .Clients}}<li><div><b>{{.Name}}</b><div class="muted when">{{.PairedAt.Format "2006-01-02 15:04"}} 配对，指纹 <code>{{.Key.Short}}</code></div></div>
<form method="post" action="/unpair"><input type="hidden" name="key" value="{{.Key}}"><button class="btn danger">取消配对</button></form></li>{{end}}</ul>
{{else}}<p class="muted none">还没有。别的设备第一次连接时，这个页面会显示配对用的 PIN。</p>{{end}}</section>
</div></main></body></html>`))
