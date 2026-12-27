// Package app is the program's own window: it joins the network, shows the
// computers, sets this one up and shows the screen of another. Everything is
// drawn by the program itself (with Ebitengine), nothing is a web page.
//
// On Linux it needs the desktop's libraries, so it is only in programs built
// with the tag "desktop"; Available tells.
package app

import (
	"context"
	"errors"
	"time"

	"github.com/xyt10/remote/internal/mesh"
)

// ErrNoWindow means that the window could not be opened here.
var ErrNoWindow = errors.New("cannot open a window")

// Computer is what the window can do with this computer. The functions may
// take a while.
type Computer interface {
	State(ctx context.Context) State
	// Join tries a join code and keeps it.
	Join(ctx context.Context, code string) error
	InstallHost(ctx context.Context, wake bool) error
	UninstallHost(ctx context.Context) error
	Unpair(ctx context.Context, client string) error
	// SetPassword sets the password that pairs without a PIN; "" removes it.
	SetPassword(ctx context.Context, password string) error
	// Update replaces the program, and the host in the background, by the
	// newest release. The window closes then, to be started again.
	Update(ctx context.Context, say func(done, total int64)) error
	// Connect joins the network to use other computers.
	Connect(ctx context.Context) (*mesh.Node, error)
}

// State describes this computer.
type State struct {
	Name      string
	Joined    bool
	Control   string // the coordinator's address
	Installed bool   // the host starts by itself
	Running   bool   // the host answers
	Status    string // who is streaming, for people; "" if nobody
	Pending   []Pending
	Clients   []Paired
	Password  bool   // one is set
	Version   string // of the host that runs; "" if it does not say
	Key       string // of that host in the network
}

// Pending is a device that wants to pair.
type Pending struct{ Name, PIN string }

// Paired is a device that may control this computer.
type Paired struct {
	Name, Key string
	Since     time.Time
}

// Options for Run.
type Options struct {
	Computer Computer
	Dir      string // for the settings
	Host     string // connect to this computer at once
	Version  string
	FFmpeg   func() string // finds the program, "" if there is none
	OpenURL  func(string)  // in a browser
	Logf     func(string, ...any)
	Close    <-chan struct{} // ends it from outside

	test *testHooks
}

// testHooks let a test watch and drive the window.
type testHooks struct {
	start func(app any)
	input func(in any) // may change what the user did
}
