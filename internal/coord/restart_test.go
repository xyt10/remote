package coord

import (
	"context"
	"testing"
	"time"

	"github.com/xyt10/remote/internal/testport"
)

// Both ports are free again when ListenAndServe returns.
func TestRestartOnSamePort(t *testing.T) {
	addr := testport.Free(t)
	for i := range 300 {
		ctx, cancel := context.WithCancel(context.Background())
		srv := NewServer("k", "")
		up := make(chan struct{})
		srv.Logf = func(string, ...any) { close(up) } // "listening on"
		done := make(chan error, 1)
		go func() { done <- srv.ListenAndServe(ctx, addr, "", "") }()
		select {
		case <-up:
		case err := <-done:
			cancel()
			t.Fatalf("start %d: %v", i, err)
		case <-time.After(5 * time.Second):
			t.Fatal("does not start")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
