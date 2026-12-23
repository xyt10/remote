package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/xyt10/remote/internal/coord"
	"github.com/xyt10/remote/internal/wol"
)

// WakeResult tells who called out for a sleeping host.
type WakeResult struct {
	Here        bool     `json:"here"`        // this computer is on its local network
	Via         []string `json:"via"`         // other nodes there
	Coordinator bool     `json:"coordinator"` // so is the coordinator
}

// Reached is false if nobody was in a position to wake the host.
func (r WakeResult) Reached() bool { return r.Here || r.Coordinator || len(r.Via) > 0 }

// ErrCannotWake means that the host never told how to wake it.
var ErrCannotWake = errors.New("this host has not told how to wake it yet")

// Wake wakes a host that is asleep or switched off. There is no answer
// except that it comes online after a while.
func (n *Node) Wake(ctx context.Context, peer coord.Node) (WakeResult, error) {
	res, err := Wake(ctx, n.hc, n.cfg.ControlURL, n.cfg.AuthKey, peer)
	self := n.Self().Name
	if slices.Contains(res.Via, self) {
		res.Here = true
		res.Via = slices.DeleteFunc(res.Via, func(s string) bool { return s == self })
	}
	return res, err
}

// Wake is Node.Wake for a program that has not joined the network.
func Wake(ctx context.Context, hc *http.Client, controlURL, authKey string, peer coord.Node) (WakeResult, error) {
	var res WakeResult
	if len(peer.Wake) == 0 {
		return res, ErrCannotWake
	}
	res.Here = wol.Send(peer.Wake) == nil
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body, _ := json.Marshal(coord.WakeRequest{Key: peer.Key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(controlURL, "/")+"/api/wake", bytes.NewReader(body))
	if err != nil {
		return res, err
	}
	req.Header.Set("Authorization", "Bearer "+authKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("coordinator: %s", resp.Status)
		} else {
			var wr coord.WakeResponse
			if err = json.NewDecoder(resp.Body).Decode(&wr); err == nil {
				res.Via, res.Coordinator = wr.Via, wr.Coordinator
			}
		}
	}
	if err != nil && res.Here {
		return res, nil // others could not be asked, but we did it ourselves
	}
	return res, err
}

func (n *Node) carryOut(o coord.WakeOrder) {
	if err := wol.Send(o.Addrs); err != nil {
		n.cfg.Logf("mesh: wake %s: %v", o.Name, err)
		return
	}
	n.cfg.Logf("mesh: sent %s a wake-up call", o.Name)
}

// Woken gets a value when someone has asked to wake this computer: they are
// about to connect, so it should not go back to sleep at once.
func (n *Node) Woken() <-chan struct{} { return n.wokenCh }

func (n *Node) liveCtx() context.Context {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.live
}

// watchSleep notices that the computer has slept: a tick came much too late.
// Connections from before are dead without anybody knowing, and waiting for
// them to time out would keep this node offline for most of a minute.
func (n *Node) watchSleep() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	last := time.Now().Round(0) // the wall clock; the other one may sleep, too
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now().Round(0)
		if d := now.Sub(last); d > 12*time.Second {
			n.cfg.Logf("mesh: back after %v of sleep", d.Round(time.Second))
			n.resume()
		}
		last = now
	}
}

// resume starts afresh with the coordinator.
func (n *Node) resume() {
	n.mu.Lock()
	n.unlive()
	n.live, n.unlive = context.WithCancel(n.ctx)
	n.resumed = time.Now()
	n.mu.Unlock()
	n.hc.CloseIdleConnections()
	n.conn.sendSTUN()
	n.kickRegister()
}
