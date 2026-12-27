package update

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

func isLocal(r *http.Request) bool {
	ip := net.ParseIP(r.URL.Hostname())
	return ip != nil && ip.IsLoopback()
}

// parseProxy reads an address as people write it, nil if it is none.
func parseProxy(s string) *url.URL {
	if s == "" {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}
