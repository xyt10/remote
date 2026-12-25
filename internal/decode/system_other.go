//go:build !windows && !darwin

package decode

import "os/exec"

func newSystem(Options) (Decoder, error) { return nil, errNoSystem }

func hide(*exec.Cmd) {}
