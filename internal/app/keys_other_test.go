//go:build windows || (desktop && !darwin)

package app

import "testing"

func checkSystemKeys(*testing.T, bool) {}

func watchSystemKeys() {}

func systemKeysSeen() string { return "" }
