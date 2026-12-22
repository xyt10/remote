//go:build !windows && !darwin && !linux

package host

import "errors"

const canLock = false

func lockScreen() error { return errors.New("not supported") }
