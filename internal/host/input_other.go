//go:build !linux && !windows

package host

func newInjector(logf func(string, ...any)) Injector {
	logf("host: input injection is not implemented on this OS yet; the stream is view-only")
	return nopInjector{logf}
}
