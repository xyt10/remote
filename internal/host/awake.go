package host

// A computer that falls asleep, or switches its screen off, cannot be
// controlled. Awake says when the host prevents that:
//
//	AwakeStream  while somebody is watching (default)
//	AwakeAlways  also while waiting for a client, on mains power: the
//	             computer stays reachable, its screen may still switch off
//	AwakeOff     never
const (
	AwakeStream = "stream"
	AwakeAlways = "always"
	AwakeOff    = "off"
)
