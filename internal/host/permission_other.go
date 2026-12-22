//go:build !darwin

package host

func ScreenCaptureAllowed() bool { return true }
func InputAllowed() bool         { return true }
