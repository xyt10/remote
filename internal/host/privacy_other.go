//go:build !windows && !darwin

package host

import "errors"

func canPrivacy() bool { return false }

func startPrivacy(func(string, ...any)) (func(), error) { return nil, errors.New("not supported") }
