package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/mesh"
	"github.com/xyt10/remote/internal/testport"
	"github.com/xyt10/remote/internal/wol"
)

// A host goes away; the coordinator remembers how to wake it, also after a
// restart, and asks the others on its network to do so. When the host is
// back, it learns that it was woken.
func TestWake(t *testing.T) {
	if len(wol.Local()) == 0 {
		t.Skip("no local network here")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	addr, state := testport.Free(t), filepath.Join(t.TempDir(), "nodes.json")
	url := "http://" + addr
	startCoord := func() (stop func()) {
		cctx, ccancel := context.WithCancel(ctx)
		srv := coord.NewServer("k", state)
		srv.Logf = logf(t)
		if err := srv.Load(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); srv.Logf("coord: ended: %v", srv.ListenAndServe(cctx, addr, "", "")) }()
		waitFor(t, "the coordinator", func() bool {
			r, err := http.Get(url + "/healthz")
			if err == nil {
				r.Body.Close()
			}
			return err == nil
		})
		return func() { ccancel(); <-done }
	}
	stop := startCoord()

	hostDir := t.TempDir()
	startHost := func() *mesh.Node {
		n, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "desk", StateDir: hostDir, Host: true, Logf: logf(t)})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	hn := startHost()
	hn.WaitNetMap(ctx)
	select {
	case <-hn.Woken():
		t.Fatal("woken by nobody")
	case <-time.After(300 * time.Millisecond):
	}
	hn.Close()
	stop()

	stop = startCoord()
	defer stop()
	cn, base := startClient(t, ctx, url, "laptop")
	called := make(chan struct{}, 10)
	lg := logf(t)
	if _, err := mesh.Start(ctx, mesh.Config{ControlURL: url, AuthKey: "k", Name: "nas", StateDir: t.TempDir(), Logf: func(f string, a ...any) {
		lg(f, a...)
		if strings.Contains(f, "wake-up call") {
			called <- struct{}{}
		}
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the network map", func() bool { return len(cn.Peers()) == 2 })

	var peers struct {
		Token string
		Peers []coord.Node
	}
	r, err := http.Get(base + "/api/peers")
	if err != nil {
		t.Fatal(err)
	}
	json.NewDecoder(r.Body).Decode(&peers)
	r.Body.Close()
	i := slices.IndexFunc(peers.Peers, func(n coord.Node) bool { return n.Name == "desk" })
	if i < 0 || peers.Peers[i].Online || !slices.Equal(peers.Peers[i].Wake, wol.Local()) {
		t.Fatalf("the host that is away: %+v", peers.Peers)
	}

	wake := func(host, token string) (*http.Response, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest("POST", base+"/api/wake?host="+host, nil)
		req.Header.Set("X-Remote-Token", token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		return r, m
	}
	if r, _ := wake("desk", "wrong"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("without the token: %s", r.Status)
	}
	if r, _ := wake("nas", peers.Token); r.StatusCode == http.StatusOK {
		t.Fatal("woke a node that never told how")
	}
	r, res := wake("desk", peers.Token)
	if r.StatusCode != http.StatusOK || res["reached"] != true || res["here"] != true || res["coordinator"] != true {
		t.Fatalf("%s %v", r.Status, res)
	}
	if via, _ := res["via"].([]any); len(via) != 1 || via[0] != "nas" {
		t.Fatalf("by way of %v", res["via"])
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("nas has not sent the packet")
	}

	hn = startHost()
	defer hn.Close()
	select {
	case <-hn.Woken():
	case <-time.After(5 * time.Second):
		t.Fatal("the host does not know that it was woken")
	}
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	if !within(10*time.Second, f) {
		t.Fatalf("still waiting for %s", what)
	}
}
