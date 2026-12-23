package coord

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/key"
	"github.com/xyt10/remote/internal/wol"
)

func register(t *testing.T, h http.Handler, priv key.Private, name string, eps []string, tamper func(*RegisterRequest)) int {
	req := RegisterRequest{Name: name, Key: priv.Public(), Endpoints: eps, OS: "linux", Host: true, Time: time.Now().Unix()}
	req.Sig = priv.Sign(req.SignedBytes())
	if tamper != nil {
		tamper(&req)
	}
	b, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/api/register", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer k")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

// A node renamed to "name-2" because of a clash must not change the
// network map on every heartbeat.
func TestDuplicateNameStable(t *testing.T) {
	s := NewServer("k", "")
	h := s.Handler()
	a, b := key.NewPrivate(), key.NewPrivate()
	register(t, h, a, "desk", nil, nil)
	register(t, h, b, "desk", nil, nil)
	if n := s.nodes[b.Public()].Name; n != "desk-2" {
		t.Fatalf("name %q", n)
	}
	v := s.version
	for i := 0; i < 3; i++ {
		register(t, h, b, "desk", nil, nil)
	}
	if s.version != v {
		t.Fatalf("version moved %d -> %d on unchanged heartbeats", v, s.version)
	}
	register(t, h, b, "laptop", nil, nil)
	if n := s.nodes[b.Public()].Name; n != "laptop" || s.version == v {
		t.Fatalf("rename not applied: %q", n)
	}
}

// Endpoints and flags are covered by the signature.
func TestRegisterSignatureCoversFields(t *testing.T) {
	s := NewServer("k", "")
	h := s.Handler()
	a := key.NewPrivate()
	if c := register(t, h, a, "pc", []string{"1.2.3.4:5"}, nil); c != http.StatusOK {
		t.Fatalf("register: %d", c)
	}
	for _, tamper := range []func(*RegisterRequest){
		func(r *RegisterRequest) { r.Endpoints = []string{"6.6.6.6:6"} },
		func(r *RegisterRequest) { r.Host = false },
		func(r *RegisterRequest) { r.OS = "windows" },
		func(r *RegisterRequest) { r.Wake = []wol.Addr{{MAC: "02:00:00:00:00:01", Net: "10.0.0.0/8"}} },
	} {
		if c := register(t, h, a, "pc", []string{"1.2.3.4:5"}, tamper); c != http.StatusUnauthorized {
			t.Fatalf("tampered request accepted: %d", c)
		}
	}
}
