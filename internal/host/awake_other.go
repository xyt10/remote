//go:build !windows && !darwin

package host

func keepScreenOn() func()  { return func() {} }
func keepReachable() func() { return func() {} }
