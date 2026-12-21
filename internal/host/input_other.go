//go:build !linux && !windows && !darwin

package host

func newInjector(opts InjectorOptions) Injector {
	opts.Logf("host: input injection is not implemented on this OS yet; the stream is view-only")
	return nopInjector{opts.Logf}
}

func canTypeText() bool { return false }
