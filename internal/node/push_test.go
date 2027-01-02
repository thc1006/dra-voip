//go:build linux

/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package node

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// relayConn is a connection to testUID's socket from this process.
type relayConn struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

// connect opens a connection to testUID's socket and returns it with the
// pushes it got as it connected.
func (tn *testNode) connect(t *testing.T) (relayConn, []authority.Push) {
	t.Helper()
	d, err := os.Open(filepath.Join(tn.Claims, testUID))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	rc := relayConn{t, c, bufio.NewReader(c)}
	// The reply to a request of no op comes after them.
	ps, _ := rc.call(authority.Request{})
	return rc, ps
}

// call sends r and returns its reply, and the pushes that came before it.
func (c relayConn) call(r authority.Request) ([]authority.Push, authority.Reply) {
	c.t.Helper()
	if _, err := c.c.Write(authority.EncodeRequest(r)); err != nil {
		c.t.Fatal(err)
	}
	_ = c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var ps []authority.Push
	for {
		b, err := c.r.ReadBytes('\n')
		if err != nil {
			c.t.Fatal(err)
		}
		p, err := authority.DecodePush(b[:len(b)-1])
		if err != nil {
			rep, err := authority.DecodeReply(b[:len(b)-1])
			if err != nil {
				c.t.Fatal(err)
			}
			return ps, rep
		}
		ps = append(ps, p)
	}
}

// askDrain makes the RelayEpoch of epoch ask for drain d.
func (tn *testNode) askDrain(t *testing.T, epoch ids.EpochID, d v1alpha1.Drain) {
	t.Helper()
	name := tn.recorded(t, epoch)
	tn.res.mu.Lock()
	defer tn.res.mu.Unlock()
	tn.res.objs[name].Spec.Drain = d
}

// A relay gets the drain its RelayEpoch asks for, with what is left of the
// deadline, once each time it changes until the relay drains.
func TestDrainRequestPushed(t *testing.T) {
	tn := newTestNode(t)
	fc := clocktesting.NewFakeClock(time.Unix(1_800_000_000, 0))
	tn.Reconcile.Clock = fc
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	c, _ := tn.connect(t)
	confirm := authority.Request{V: 2, Op: authority.OpConfirmStart, Epoch: epoch.String()}
	if ps, rep := c.call(confirm); len(ps) != 0 || rep.Result != authority.OK {
		t.Fatalf("ConfirmStart before a drain is asked: pushes %+v, reply %+v", ps, rep)
	}
	drain := v1alpha1.Drain{Requested: true, Deadline: fc.Now().Add(time.Minute).Format(time.RFC3339)}
	want := authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch.String(), DeadlineMs: 60000}
	sync := func(d v1alpha1.Drain) {
		t.Helper()
		tn.askDrain(t, epoch, d)
		for range 2 {
			if err := tn.SyncEpochStatus(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	sync(drain)
	if ps, rep := c.call(confirm); !slices.Equal(ps, []authority.Push{want}) || rep.Result != authority.OK {
		t.Errorf("pushes %+v, reply %+v; want %+v once, OK", ps, rep, want)
	}
	// An earlier deadline, passed by now.
	fc.Step(2 * time.Minute)
	drain.Deadline = fc.Now().Add(-time.Second).Format(time.RFC3339)
	sync(drain)
	want.DeadlineMs = 0
	if ps, _ := c.call(confirm); !slices.Equal(ps, []authority.Push{want}) {
		t.Errorf("pushes %+v, want %+v", ps, want)
	}
	if ps, rep := c.call(authority.Request{V: 2, Op: authority.OpReportDraining, Epoch: epoch.String()}); len(ps) != 0 || rep.Result != authority.OK {
		t.Fatalf("ReportDraining: pushes %+v, reply %+v", ps, rep)
	}
	// The relay's report, not the push, is the source.
	if src := tn.epochOf(t, epoch).Draining.Source; src != "ReportDraining" {
		t.Errorf("draining from %q, want ReportDraining", src)
	}
	drain.Deadline = fc.Now().Add(-time.Minute).Format(time.RFC3339)
	sync(drain)
	if ps, _ := c.call(confirm); len(ps) != 0 {
		t.Errorf("pushes %+v once Draining", ps)
	}
}

// A relay that connects gets the drain asked of its epoch, with what is
// left of the deadline, until it drains.
func TestDrainRequestOnConnecting(t *testing.T) {
	tn := newTestNode(t)
	fc := clocktesting.NewFakeClock(time.Unix(1_800_000_000, 0))
	tn.Reconcile.Clock = fc
	alive := true
	epoch := tn.serving(t, &alive)
	// The socket's goroutine reads it, with no other ordering than the socket.
	var gone atomic.Bool
	tn.Alive = func(proc.Identity) (bool, error) { return !gone.Load(), nil }
	tn.block(t) // the socket's goroutine views state.db first, so it reads Alive after this
	if _, ps := tn.connect(t); len(ps) != 0 {
		t.Errorf("pushes %+v before a drain is asked", ps)
	}
	tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true, Deadline: fc.Now().Add(time.Minute).Format(time.RFC3339)})
	if err := tn.SyncEpochStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.Step(2 * time.Minute)
	want := authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch.String()}
	c, ps := tn.connect(t)
	if !slices.Equal(ps, []authority.Push{want}) {
		t.Errorf("pushes %+v, want %+v", ps, want)
	}
	// Another process than the epoch's.
	gone.Store(true)
	if _, ps := tn.connect(t); len(ps) != 0 {
		t.Errorf("pushes %+v to a caller not the epoch's", ps)
	}
	gone.Store(false)
	if ps, rep := c.call(authority.Request{V: 2, Op: authority.OpReportDraining, Epoch: epoch.String()}); rep.Result != authority.OK {
		t.Fatalf("ReportDraining: pushes %+v, reply %+v", ps, rep)
	}
	if _, ps := tn.connect(t); len(ps) != 0 {
		t.Errorf("pushes %+v once Draining", ps)
	}
}

// The events have each connection of the epoch's relay, and no other
// process's.
func TestRelayConnectedEvent(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	var gone atomic.Bool
	tn.Alive = func(proc.Identity) (bool, error) { return !gone.Load(), nil }
	tn.block(t) // the socket's goroutine views state.db first, so it reads Alive after this
	want := fmt.Sprintf(`"kind":"relay-connected","data":{"claim":%q,"epoch":%q}`, testUID, epoch)
	for i, other := range []bool{false, true, false} {
		gone.Store(other)
		tn.connect(t)
		_ = tn.Events.Record("connected", nil) // its lock orders the read of log after the socket's writes
		if n := strings.Count(tn.log.String(), want); n != []int{1, 1, 2}[i] {
			t.Errorf("connection %d: %d events with %s, want %d; events %s", i, n, want, []int{1, 1, 2}[i], tn.log.String())
		}
	}
}

// The drain asked of a RelayEpoch whose name is not recorded goes to the
// relay too.
func TestDrainRequestWithoutName(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true})
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
		return tx.tx.ChangeEpoch(tn.Record, epoch, func(e *state.Epoch) error {
			e.RelayEpoch = ""
			return nil
		})
	})
	if err := errors.Join(err, tn.SyncEpochStatus(t.Context())); err != nil {
		t.Fatal(err)
	}
	want := authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch.String(), DeadlineMs: authority.MaxDeadlineMs}
	if _, ps := tn.connect(t); !slices.Equal(ps, []authority.Push{want}) {
		t.Errorf("pushes %+v, want %+v", ps, want)
	}
}

// A relay of v 2 gets a drain request at each change of its block while
// Starting or Serving; one of v 1 gets none.
func TestDrainRequestOnStateChange(t *testing.T) {
	for _, proto := range []uint8{1, 2} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		tn.setProto(t, epoch, proto)
		c, _ := tn.connect(t)
		tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true})
		if err := tn.SyncEpochStatus(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, rep := c.call(authority.Request{V: int(proto), Op: authority.OpConfirmStart, Epoch: epoch.String()})
		var want []authority.Push
		if proto == 2 {
			// Starting, then Serving; a drain without a deadline has the longest.
			p := authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch.String(), DeadlineMs: authority.MaxDeadlineMs}
			want = []authority.Push{p, p}
		}
		if !slices.Equal(got, want) || rep.Result != authority.OK {
			t.Errorf("v %d: pushes %+v, reply %+v; want %+v, OK", proto, got, rep, want)
		}
	}
}

// An ended epoch keeps no drain, whether its RelayEpoch still asks for one
// or is gone.
func TestDrainForgottenAtEnd(t *testing.T) {
	for _, gone := range []bool{false, true} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true})
		if err := tn.SyncEpochStatus(t.Context()); err != nil {
			t.Fatal(err)
		}
		if gone {
			if err := tn.res.Delete(t.Context(), tn.recorded(t, epoch), metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
			t.Fatalf("drain report: %+v", r)
		}
		alive, tn.dumps = false, nil
		if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) == "" {
			t.Fatalf("relay ended: %v, end %q", err, tn.ended(t, epoch))
		}
		if err := tn.SyncEpochStatus(t.Context()); err != nil {
			t.Fatal(err)
		}
		tn.mu.Lock()
		d, ok := tn.drains[epoch]
		tn.mu.Unlock()
		if ok {
			t.Errorf("RelayEpoch gone %v: ended epoch keeps drain %+v", gone, d)
		}
	}
}

// The token of Kamailio's first registration is recorded before the relay
// gets Registered, which it gets again on each connection.
func TestRegisteredPushed(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	c, _ := tn.connect(t)
	confirm := authority.Request{V: 2, Op: authority.OpConfirmStart, Epoch: epoch.String()}
	want := []authority.Push{{V: 2, Push: authority.PushRegistered, Epoch: epoch.String()}}
	for _, step := range []struct {
		k       v1alpha1.RelayKamailioStatus
		pushes  []authority.Push
		token   string
		failing bool
	}{
		{v1alpha1.RelayKamailioStatus{Token: "t0"}, nil, "", false},
		{v1alpha1.RelayKamailioStatus{Registered: true}, nil, "", false},
		{v1alpha1.RelayKamailioStatus{Registered: true, Token: strings.Repeat("t", 33)}, nil, "", true},
		{v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1"}, want, "t1", false},
		// Kamailio restarted: the first token stays.
		{v1alpha1.RelayKamailioStatus{Registered: true, Token: "t2"}, nil, "t1", false},
	} {
		name := tn.recorded(t, epoch)
		tn.res.mu.Lock()
		tn.res.objs[name].Status.Kamailio = step.k
		tn.res.mu.Unlock()
		txids := []int{tn.txid(t)}
		for range 2 {
			if err := tn.SyncEpochStatus(t.Context()); (err != nil) != step.failing {
				t.Fatalf("%+v: SyncEpochStatus: %v", step.k, err)
			}
			txids = append(txids, tn.txid(t))
		}
		ps, _ := c.call(confirm)
		got := tn.epochOf(t, epoch).RegisteredToken
		if wrote := txids[1] != txids[0]; !slices.Equal(ps, step.pushes) || got != step.token || wrote != (step.pushes != nil) || txids[2] != txids[1] {
			t.Errorf("%+v: pushes %+v, token %q, txids %v; want %+v, %q, one write with the push", step.k, ps, got, txids, step.pushes, step.token)
		}
	}
	if _, ps := tn.connect(t); !slices.Equal(ps, want) {
		t.Errorf("pushes on connecting %+v, want %+v", ps, want)
	}
}

// The mark of an epoch that was never ready to register does not take the
// place of its token.
func TestRegisteredNeverReady(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	k := v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1", Candidate: true}
	if err := tn.registered(t.Context(), epoch, k); err != nil || tn.epochOf(t, epoch).RegisteredToken != "t1" {
		t.Errorf("%v, token %q, want t1", err, tn.epochOf(t, epoch).RegisteredToken)
	}
}
