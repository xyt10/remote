package host

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/stream"
)

// PairedClient is a client allowed to stream from this host.
type PairedClient struct {
	Key      key.Public `json:"key"`
	Name     string     `json:"name"`
	PairedAt time.Time  `json:"paired_at"`
}

// PendingPIN is a PIN waiting to be typed into a client.
type PendingPIN struct {
	Client   key.Public `json:"client"`
	Name     string     `json:"name"`
	PIN      string     `json:"pin"`
	Expires  time.Time  `json:"expires"`
	issued   time.Time
	attempts int
}

// Limits against guessing PINs. A PIN has 10,000 values; a client gets 3
// tries per PIN, a fresh PIN at most every pinReuse, and the host stops
// pairing after too many wrong PINs, so online guessing cannot get far.
const (
	pinTries          = 3
	pinReuse          = 30 * time.Second // a new request within this keeps the old PIN
	maxPINsPerHour    = 5                // per client
	maxFailuresHour   = 10               // all clients together
	maxFailuresForAll = 30               // until the host restarts
)

// ErrPairingLocked is returned once too many wrong PINs were entered.
var ErrPairingLocked = errors.New("too many wrong PINs: pairing is locked, restart the host to unlock it")

// Pairing stores which clients may connect (Moonlight-style pairing: a PIN
// shown on one side is entered on the other, proving the user controls both
// machines).
type Pairing struct {
	path string

	mu        sync.Mutex
	clients   map[key.Public]PairedClient
	pending   map[key.Public]*PendingPIN
	issued    map[key.Public][]time.Time // PINs handed out per client (last hour)
	failures  []time.Time                // wrong PINs (last hour)
	failTotal int
	password  string // stream.PasswordKey, "" if there is none
	notify    func(*PendingPIN)
}

func loadPairing(path string) (*Pairing, error) {
	p := &Pairing{path: path, clients: map[key.Public]PairedClient{}, pending: map[key.Public]*PendingPIN{}, issued: map[key.Public][]time.Time{}}
	if b, err := os.ReadFile(p.passwordPath()); err == nil {
		p.password = strings.TrimSpace(string(b))
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var list []PairedClient
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, c := range list {
		p.clients[c.Key] = c
	}
	return p, nil
}

func (p *Pairing) saveLocked() error {
	list := make([]PairedClient, 0, len(p.clients))
	for _, c := range p.clients {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].PairedAt.Before(list[j].PairedAt) })
	b, _ := json.MarshalIndent(list, "", "  ")
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// IsPaired reports whether k may stream.
func (p *Pairing) IsPaired(k key.Public) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.clients[k]
	return ok
}

// Clients lists paired clients.
func (p *Pairing) Clients() []PairedClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []PairedClient
	for _, c := range p.clients {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Pending lists PINs that are waiting.
func (p *Pairing) Pending() []PendingPIN {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []PendingPIN
	for k, pp := range p.pending {
		if time.Now().After(pp.Expires) {
			delete(p.pending, k)
			continue
		}
		out = append(out, *pp)
	}
	return out
}

func recent(ts []time.Time, now time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < time.Hour {
			out = append(out, t)
		}
	}
	return out
}

func (p *Pairing) passwordPath() string {
	return filepath.Join(filepath.Dir(p.path), "password.key")
}

// MinPassword is the shortest password a host takes, in characters.
const MinPassword = 6

// SetPassword sets what pairs a client without anybody at the host, or
// removes it ("").
func (p *Pairing) SetPassword(password string, host key.Public) error {
	k := ""
	if password != "" {
		if utf8.RuneCountInString(password) < MinPassword {
			return fmt.Errorf("the password needs at least %d characters", MinPassword)
		}
		k = stream.PasswordKey(password, host)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if k == "" {
		if err := os.Remove(p.passwordPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else if err := os.WriteFile(p.passwordPath(), []byte(k+"\n"), 0o600); err != nil {
		return err
	}
	p.password = k
	return nil
}

// HasPassword tells whether there is one.
func (p *Pairing) HasPassword() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.password != ""
}

// FinishPassword checks a proof of the password and pairs the client.
func (p *Pairing) FinishPassword(k key.Public, name string, host key.Public, proof string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.password == "" {
		return errors.New("no password is set")
	}
	p.failures = recent(p.failures, time.Now())
	if p.failTotal >= maxFailuresForAll {
		return ErrPairingLocked
	}
	if len(p.failures) >= maxFailuresHour {
		return errors.New("too many wrong PINs: try again in an hour")
	}
	want := stream.PasswordProof(p.password, k, host)
	if subtle.ConstantTimeCompare([]byte(want), []byte(proof)) != 1 {
		p.failures = append(p.failures, time.Now())
		p.failTotal++
		return errors.New("wrong password")
	}
	delete(p.pending, k)
	p.clients[k] = PairedClient{Key: k, Name: name, PairedAt: time.Now()}
	return p.saveLocked()
}

// Start creates a PIN for client k, or keeps the one it got moments ago.
func (p *Pairing) Start(k key.Public, name string) (*PendingPIN, error) {
	now := time.Now()
	p.mu.Lock()
	p.failures = recent(p.failures, now)
	if p.failTotal >= maxFailuresForAll {
		p.mu.Unlock()
		return nil, ErrPairingLocked
	}
	if len(p.failures) >= maxFailuresHour {
		p.mu.Unlock()
		return nil, errors.New("too many wrong PINs: try again in an hour")
	}
	if old := p.pending[k]; old != nil && now.Before(old.Expires) && now.Sub(old.issued) < pinReuse {
		// Asking again right away does not reset the attempt counter.
		p.mu.Unlock()
		return old, nil
	}
	p.issued[k] = recent(p.issued[k], now)
	if len(p.issued[k]) >= maxPINsPerHour {
		p.mu.Unlock()
		return nil, errors.New("too many PIN requests: try again later")
	}
	p.issued[k] = append(p.issued[k], now)
	n, _ := rand.Int(rand.Reader, big.NewInt(10000))
	pp := &PendingPIN{Client: k, Name: name, PIN: fmt.Sprintf("%04d", n.Int64()), Expires: now.Add(2 * time.Minute), issued: now}
	p.pending[k] = pp
	cb := p.notify
	p.mu.Unlock()
	if cb != nil {
		cb(pp)
	}
	return pp, nil
}

// Finish checks a proof and pairs the client if it matches.
func (p *Pairing) Finish(k key.Public, host key.Public, proof string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pp := p.pending[k]
	if pp == nil || time.Now().After(pp.Expires) {
		delete(p.pending, k)
		return fmt.Errorf("no pairing in progress, request a new PIN")
	}
	want := stream.PairProof(pp.PIN, k, host)
	if subtle.ConstantTimeCompare([]byte(want), []byte(proof)) != 1 {
		pp.attempts++
		p.failures = append(p.failures, time.Now())
		p.failTotal++
		if p.failTotal >= maxFailuresForAll {
			clear(p.pending)
			return ErrPairingLocked
		}
		if pp.attempts >= pinTries {
			delete(p.pending, k)
			return fmt.Errorf("wrong PIN, too many attempts: request a new PIN")
		}
		return fmt.Errorf("wrong PIN")
	}
	delete(p.pending, k)
	p.clients[k] = PairedClient{Key: k, Name: pp.Name, PairedAt: time.Now()}
	return p.saveLocked()
}

// Unpair removes a client.
func (p *Pairing) Unpair(k key.Public) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.clients, k)
	return p.saveLocked()
}
