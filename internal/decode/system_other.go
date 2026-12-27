//go:build !windows && !darwin

package decode

import "os/exec"

func newSystem(string, Options) (Decoder, error) { return nil, errNoSystem }

func hide(*exec.Cmd) {}

// Hardware lists the codecs beyond H.264 that the graphics card decodes, the
// best first.
func Hardware() []string { return nil }
