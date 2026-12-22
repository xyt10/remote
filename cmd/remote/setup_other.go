//go:build !windows && !darwin && !linux

package main

func setupPlatform() bool { return true }
