//go:build linux

package host

// platformAudio captures what the default output plays, through the
// PulseAudio (or PipeWire's pulse) monitor source.
func platformAudio(ffmpeg string, logf func(string, ...any)) (*audioInput, error) {
	return &audioInput{args: []string{"-f", "pulse", "-fragment_size", "3840", "-i", "@DEFAULT_MONITOR@"}}, nil
}
