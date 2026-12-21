package mesh

import (
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"time"

	"github.com/xyt10/remote/internal/key"
)

// Every QUIC connection between nodes is TLS 1.3 with self-signed
// certificates made from the node keys. Instead of a CA, each side checks
// that the certificate key is the peer key from the network map ("pinning"),
// which gives the same end-to-end guarantee as WireGuard's static keys.

func selfCert(priv key.Private) tls.Certificate {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "remote-node-" + priv.Public().Short()},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(nil, tmpl, tmpl, priv.Ed25519().Public(), priv.Ed25519())
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv.Ed25519()}
}

func certKey(rawCerts [][]byte) (key.Public, error) {
	if len(rawCerts) == 0 {
		return key.Public{}, errors.New("no peer certificate")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return key.Public{}, err
	}
	pk, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return key.Public{}, errors.New("peer certificate is not ed25519")
	}
	k, _ := key.FromSlice(pk)
	return k, nil
}

// PeerKey returns the authenticated key of the remote side of a TLS state.
func PeerKey(cs tls.ConnectionState) (key.Public, error) {
	var raw [][]byte
	for _, c := range cs.PeerCertificates {
		raw = append(raw, c.Raw)
	}
	return certKey(raw)
}

func clientTLS(priv key.Private, want key.Public, alpn string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{selfCert(priv)},
		NextProtos:         []string{alpn},
		ServerName:         "remote-node",
		InsecureSkipVerify: true, // replaced by the pinning check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			k, err := certKey(raw)
			if err != nil {
				return err
			}
			if k != want {
				return errors.New("peer presented the wrong key")
			}
			return nil
		},
	}
}

func serverTLS(priv key.Private, alpn string, known func(key.Public) bool) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{selfCert(priv)},
		NextProtos:   []string{alpn},
		ClientAuth:   tls.RequireAnyClientCert,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			k, err := certKey(raw)
			if err != nil {
				return err
			}
			if !known(k) {
				return errors.New("client key is not in the network map")
			}
			return nil
		},
	}
}
