//go:build !darwin

package main

import (
	"context"
	"errors"
)

// The host of the sign-in screen is for macOS; Windows has a service.

func runInstallLogin([]string) error                     { return errors.New("not macOS") }
func runUninstallLogin() error                           { return errors.New("not macOS") }
func uninstallLoginHost() error                          { return nil }
func runLoginHost(context.Context) error                 { return errors.New("not macOS") }
func addLoginHost(string, []string)                      {}
func serveInTurn(ctx context.Context, o *hostOpts) error { return serveHost(ctx, o) }
