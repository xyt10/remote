// Package key holds node identity keys.
//
// Every node (host, client) has a long-lived ed25519 key pair. The public key
// is the node's identity in the mesh: the coordination server hands out
// public keys, the relay routes by public key, disco messages are signed with
// it, and QUIC/TLS handshakes are pinned to it. This mirrors how Tailscale
// identifies nodes by their node key instead of by IP address.
package key

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Public is a node's public key.
type Public [ed25519.PublicKeySize]byte

// String returns the hex encoding of the key.
func (p Public) String() string { return hex.EncodeToString(p[:]) }

// Short returns an abbreviated form for logs.
func (p Public) Short() string { return hex.EncodeToString(p[:4]) }

// IsZero reports whether p is the zero key.
func (p Public) IsZero() bool { return p == Public{} }

// Verify checks sig over msg.
func (p Public) Verify(msg, sig []byte) bool {
	return len(sig) == ed25519.SignatureSize && ed25519.Verify(ed25519.PublicKey(p[:]), msg, sig)
}

// MarshalText implements encoding.TextMarshaler.
func (p Public) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (p *Public) UnmarshalText(b []byte) error {
	k, err := ParsePublic(string(b))
	if err != nil {
		return err
	}
	*p = k
	return nil
}

// ParsePublic parses a hex encoded public key.
func ParsePublic(s string) (Public, error) {
	var p Public
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return p, fmt.Errorf("bad key: %w", err)
	}
	if len(b) != len(p) {
		return p, errors.New("bad key length")
	}
	copy(p[:], b)
	return p, nil
}

// FromSlice converts a raw 32 byte slice to a Public key.
func FromSlice(b []byte) (Public, bool) {
	var p Public
	if len(b) != len(p) {
		return p, false
	}
	copy(p[:], b)
	return p, true
}

// Private is a node's private key.
type Private struct {
	k ed25519.PrivateKey
}

// NewPrivate generates a new random key.
func NewPrivate() Private {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return Private{k: k}
}

// Public returns the public half of k.
func (k Private) Public() Public {
	var p Public
	copy(p[:], k.k.Public().(ed25519.PublicKey))
	return p
}

// Sign signs msg.
func (k Private) Sign(msg []byte) []byte { return ed25519.Sign(k.k, msg) }

// Ed25519 returns the underlying key (for TLS certificates).
func (k Private) Ed25519() ed25519.PrivateKey { return k.k }

// LoadOrCreate reads the key stored at path, creating a new one if missing.
func LoadOrCreate(path string) (Private, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return Private{}, fmt.Errorf("corrupt key file %s", path)
		}
		return Private{k: ed25519.NewKeyFromSeed(seed)}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Private{}, err
	}
	k := NewPrivate()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Private{}, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(k.k.Seed())+"\n"), 0o600); err != nil {
		return Private{}, err
	}
	return k, nil
}
