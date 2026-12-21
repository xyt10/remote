package host

import (
	"encoding/json"
	"html/template"
	"net"
	"net/http"
	"strings"

	"github.com/xyt10/remote/internal/key"
)

// AdminHandler serves a small local page (like Sunshine's web UI) showing
// pairing PINs and paired clients. Bind it to localhost only.
func (h *Host) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		adminTmpl.Execute(w, map[string]any{
			"Self":    h.node.Self(),
			"Status":  h.Status(),
			"Pending": h.pairing.Pending(),
			"Clients": h.pairing.Clients(),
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
			"pending": h.pairing.Pending(), "clients": h.pairing.Clients(),
		})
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
		h.pairing.Unpair(k)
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

var adminTmpl = template.Must(template.New("admin").Parse(`<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="3"><title>Remote 主机 · {{.Self.Name}}</title>
<style>
body{font:15px/1.5 system-ui,-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;background:#0f1115;color:#e6e6e6;margin:0;padding:32px;max-width:720px}
h1{font-size:20px;margin:0 0 4px} .muted{color:#8a8f98} code{font:13px ui-monospace,monospace;color:#9fb3c8}
.card{background:#171a21;border:1px solid #262a33;border-radius:10px;padding:16px 20px;margin:16px 0}
.pin{font:600 44px ui-monospace,monospace;letter-spacing:10px;color:#7cc4ff}
table{width:100%;border-collapse:collapse} td{padding:6px 0;border-top:1px solid #262a33}
button{background:#2a2f3a;color:#e6e6e6;border:1px solid #3a404d;border-radius:6px;padding:4px 10px;cursor:pointer}
</style></head><body>
<h1>{{.Self.Name}} <span class="muted">· {{.Self.IP}}</span></h1>
<div class="muted">状态：{{.Status}}</div>
{{range .Pending}}<div class="card"><div>设备 <b>{{.Name}}</b> 请求配对，在客户端输入：</div><div class="pin">{{.PIN}}</div><div class="muted">有效期至 {{.Expires.Format "15:04:05"}}</div></div>{{end}}
<div class="card"><b>已配对设备</b>
{{if .Clients}}<table>{{range .Clients}}<tr><td>{{.Name}}<br><code>{{.Key.Short}}</code></td><td class="muted">{{.PairedAt.Format "2006-01-02 15:04"}}</td>
<td style="text-align:right"><form method="post" action="/unpair"><input type="hidden" name="key" value="{{.Key}}"><button>取消配对</button></form></td></tr>{{end}}</table>
{{else}}<div class="muted">还没有。客户端第一次连接时，这里会显示配对 PIN。</div>{{end}}</div>
</body></html>`))
