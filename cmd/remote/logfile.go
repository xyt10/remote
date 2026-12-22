package main

import (
	"log"
	"os"
	"runtime/debug"
	"sync"
)

// logFile is a log that cannot fill the disk: when it reaches max bytes it
// becomes <path>.old, replacing the one before.
type logFile struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	n    int64
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.n+int64(len(p)) > l.max {
		l.f.Close()
		l.f = nil
		os.Remove(l.path + ".old")
		os.Rename(l.path, l.path+".old")
	}
	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 0, err
		}
		l.f, l.n = f, 0
		if st, err := f.Stat(); err == nil {
			l.n = st.Size()
		}
	}
	n, err := l.f.Write(p)
	l.n += int64(n)
	return n, err
}

// logTo sends the log, and a crash report if it comes to that, to a file:
// for processes that have no console.
func logTo(path string) {
	log.SetFlags(log.Ldate | log.Ltime)
	log.SetOutput(&logFile{path: path, max: 5 << 20})
	if f, err := os.OpenFile(path+".crash", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		debug.SetCrashOutput(f, debug.CrashOptions{})
		f.Close()
	}
}
