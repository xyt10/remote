//go:build !darwin

package main

import "context"

const appID = "io.github.xyt10.remote"

func installApp(exe string) (string, error) { return exe, nil }
func removeApp()                            {}

func askPermissions(context.Context, bool) {}
func checkPermissions() int                { return 0 }
