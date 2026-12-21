package host

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"sort"
	"sync"
	"time"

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
	attempts int
}

// Pairing stores which clients may connect (Moonlight-style pairing: a PIN
// shown on one side is entered on the other, proving the user controls both
// machines).
type Pairing struct {
	path string

	mu      sync.Mutex
	clients map[key.Public]PairedClient
	pending map[key.Public]*PendingPIN
	notify  func(*PendingPIN)
}

func loadPairing(path string) (*Pairing, error) {
	p := &Pairing{path: path, clients: map[key.Public]PairedClient{}, pending: map[key.Public]*PendingPIN{}}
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

// Start creates a PIN for client k.
func (p *Pairing) Start(k key.Public, name string) *PendingPIN {
	n, _ := rand.Int(rand.Reader, big.NewInt(10000))
	pp := &PendingPIN{Client: k, Name: name, PIN: fmt.Sprintf("%04d", n.Int64()), Expires: time.Now().Add(2 * time.Minute)}
	p.mu.Lock()
	p.pending[k] = pp
	cb := p.notify
	p.mu.Unlock()
	if cb != nil {
		cb(pp)
	}
	return pp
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
		if pp.attempts >= 3 {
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
