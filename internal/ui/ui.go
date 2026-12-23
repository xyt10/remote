// Package ui holds the look that the three local pages share: the start page,
// the client and the host's admin page.
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"path"
	"time"
)

//go:embed files
var files embed.FS

// FontLicense is the license of the embedded typeface.
//
//go:embed files/archivo-OFL.txt
var FontLicense string

// The registry of a Windows computer can say anything about file types.
var types = map[string]string{
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
}

// Handler serves the shared files; mount it at /ui/.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		b, err := files.ReadFile("files/" + name)
		typ := types[path.Ext(name)]
		if err != nil || typ == "" {
			http.NotFound(w, r)
			return
		}
		sum := sha256.Sum256(b)
		w.Header().Set("Content-Type", typ)
		// Kept by the browser, but asked for each time: an update shows at once.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}
