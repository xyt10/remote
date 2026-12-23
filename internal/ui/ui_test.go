package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	get := func(path, etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		Handler().ServeHTTP(w, r)
		return w
	}
	for path, typ := range map[string]string{"/ui/ui.css": "text/css; charset=utf-8", "/ui/icon.svg": "image/svg+xml", "/ui/archivo.woff2": "font/woff2"} {
		w := get(path, "")
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != typ || w.Body.Len() == 0 {
			t.Errorf("%s: %d %v, %d bytes", path, w.Code, w.Header(), w.Body.Len())
		}
		if w := get(path, w.Header().Get("ETag")); w.Code != http.StatusNotModified {
			t.Errorf("%s again: %d", path, w.Code)
		}
	}
	if w := get("/ui/", ""); w.Code != http.StatusNotFound {
		t.Errorf("the directory: %d", w.Code)
	}
	if !strings.Contains(FontLicense, "SIL Open Font License") {
		t.Error("no font license")
	}
}
