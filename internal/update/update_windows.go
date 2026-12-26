package update

import (
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// quiet keeps a console window from flashing up.
func quiet(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// proxy is that of the environment, or the one in the system's settings.
func proxy(r *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(r); u != nil || err != nil || isLocal(r) {
		return u, err
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()
	if on, _, err := k.GetIntegerValue("ProxyEnable"); err != nil || on == 0 {
		return nil, nil
	}
	s, _, err := k.GetStringValue("ProxyServer")
	if err != nil {
		return nil, nil
	}
	// One for everything, or "http=a:1;https=b:2".
	if strings.Contains(s, "=") {
		all := s
		s = ""
		for _, p := range strings.Split(all, ";") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), "https="); ok {
				s = v
			}
		}
	}
	return parseProxy(s), nil
}
