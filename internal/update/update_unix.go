//go:build !darwin && !windows

package update

import (
	"net/http"
	"net/url"
	"os/exec"
)

func quiet(*exec.Cmd) {}

func proxy(r *http.Request) (*url.URL, error) { return http.ProxyFromEnvironment(r) }
