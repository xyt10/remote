package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// joinConfig is how this computer joins the network. The start page saves
// it, and it stands in for -control and -authkey when they are not given.
type joinConfig struct {
	Control string `json:"control"`
	AuthKey string `json:"authkey"`
}

func joinConfigPath() string {
	return filepath.Join(filepath.Dir(defaultStateDir("host")), "join.json")
}

func loadJoinConfig() (c joinConfig) {
	if b, err := os.ReadFile(joinConfigPath()); err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

func (c joinConfig) save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	p := joinConfigPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

// joinDefaults returns the address and key to use when a command is started
// without them: the environment first, then what the start page saved.
func joinDefaults() (control, authKey string) {
	c := loadJoinConfig()
	if v := os.Getenv("REMOTE_CONTROL"); v != "" {
		c.Control = v
	}
	if v := os.Getenv("REMOTE_AUTHKEY"); v != "" {
		c.AuthKey = v
	}
	return c.Control, c.AuthKey
}

// normalizeControl completes an address, and takes the key out of a join
// code, which is address and key in one: http://1.2.3.4:7470#key
func normalizeControl(control, authKey string) (string, string) {
	control = strings.TrimSpace(control)
	if u, k, ok := strings.Cut(control, "#"); ok {
		control = u
		if k != "" {
			authKey = k
		}
	}
	if control != "" && !strings.Contains(control, "://") {
		control = "http://" + control
	}
	return strings.TrimRight(control, "/"), strings.TrimSpace(authKey)
}
