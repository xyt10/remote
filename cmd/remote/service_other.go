//go:build !windows

package main

import (
	"context"
	"errors"
)

// The service mode is for Windows; launchd and systemd do the job elsewhere.

var errNoAdmin = errors.New("administrator rights needed")

func installHostService([]string, bool) error { return errors.New("not Windows") }
func uninstallHostService() error             { return errors.New("not Windows") }
func serviceExists() bool                     { return false }
func runInstallService([]string) error        { return errors.New("not Windows") }
func runUninstallService() error              { return errors.New("not Windows") }
func runService() error                       { return errors.New("not Windows") }
func runServiceWorker(context.Context) error  { return errors.New("not Windows") }

func userProgram(exe string) (string, error) { return exe, nil }
