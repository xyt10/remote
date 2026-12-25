//go:build !windows && !darwin && !linux

package host

import "errors"

const canPower = false

func power(string) error { return errors.New("not supported") }
