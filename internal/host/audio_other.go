//go:build !linux && !windows && !darwin

package host

func platformAudio(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
	logf("host: no default audio capture on this OS; pass -audio with ffmpeg input arguments")
	return nil, nil
}
