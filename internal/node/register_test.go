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
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/state"
)

// readyToRegister sends ReadyToRegister of epoch on testUID's socket from pid.
func (tn *testNode) readyToRegister(ctx context.Context, pid int, epoch ids.EpochID) authority.Reply {
	return claimSocket{tn.Node, testUID}.ReadyToRegister(ctx, authority.Caller{PID: pid}, epoch.String())
}

// waitingReady sends ReadyToRegister of epoch and returns once the request
// waits for the sync on the returned clock, with its reply's channel.
func (tn *testNode) waitingReady(t *testing.T, epoch ids.EpochID) (*clocktesting.FakeClock, chan authority.Reply) {
	t.Helper()
	fc := clocktesting.NewFakeClock(time.Now())
	tn.Reconcile.Clock = fc
	got := make(chan authority.Reply, 1)
	go func() { got <- tn.readyToRegister(t.Context(), os.Getpid(), epoch) }()
	for !fc.HasWaiters() {
		select {
		case r := <-got:
			t.Fatalf("reply %+v before the sync", r)
		default:
			runtime.Gosched()
		}
	}
	return fc, got
}

// ReadyToRegister waits for the sync of the confirm before it writes, and
// gets OK again with no write.
func TestReadyToRegister(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	marked := false // state.db's mark as the epoch-ready event is written
	tn.Events = events.New(io.MultiWriter(&tn.log, onEvent{"epoch-ready", new(sync.Once), func() {
		err := state.View(tn.Ledger.DB, func(tx *state.LocalTx) error {
			e, _, err := tx.Epoch(testRecord, epoch)
			marked = e.ReadyToRegister
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}}), testUID, 0, func() (int64, int64) { return 0, 0 })
	ctx, cancel := context.WithTimeout(t.Context(), 3*requestPoll)
	defer cancel()
	if r := tn.readyToRegister(ctx, os.Getpid(), epoch); r.Result != authority.Unavailable || tn.epochOf(t, epoch).ReadyToRegister {
		t.Fatalf("before the sync: reply %+v, ready %v; want Unavailable, not ready", r, tn.epochOf(t, epoch).ReadyToRegister)
	}
	fc, got := tn.waitingReady(t, epoch)
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.Step(requestPoll)
	if r := <-got; r.Result != authority.OK || !tn.epochOf(t, epoch).ReadyToRegister {
		t.Fatalf("after the sync: reply %+v, ready %v; want OK, ready", r, tn.epochOf(t, epoch).ReadyToRegister)
	}
	// The mark is local: no tightening for a sync.
	if g, err := tn.gen(t); err != nil || g.LocalGen != g.AckedGen || tn.block(t).State != "Serving" {
		t.Errorf("localGen %d, ackedGen %d, %v, block %s; want equal, Serving", g.LocalGen, g.AckedGen, err, tn.block(t).State)
	}
	before := tn.txid(t)
	if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.OK || tn.txid(t) != before {
		t.Errorf("again: reply %+v, txid %d to %d; want OK, no write", r, before, tn.txid(t))
	}
	want := `"kind":"epoch-ready","data":{"block":"` + testBlock + `","claim":"` + testUID + `","epoch":"` + epoch.String() + `"}`
	if n := strings.Count(tn.log.String(), `"kind":"epoch-ready"`); n != 1 || !strings.Contains(tn.log.String(), want) || !marked {
		t.Errorf("%d epoch-ready events, marked at the event %v; want one %s, after the commit", n, marked, want)
	}
}

// The block leaves Serving while the request waits: the check in the
// transaction refuses it.
func TestReadyToRegisterRechecksBlock(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	fc, got := tn.waitingReady(t, epoch)
	tn.setBlock(t, "Quarantined", false)
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.Step(requestPoll)
	if r := <-got; r.Result != authority.NotPrepared || tn.epochOf(t, epoch).ReadyToRegister {
		t.Errorf("reply %+v, ready %v; want %s, not ready", r, tn.epochOf(t, epoch).ReadyToRegister, authority.NotPrepared)
	}
}

// A draining epoch gets OK at once, unsynced, with no write.
func TestReadyToRegisterWhileDraining(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("report: %+v", r)
	}
	before := tn.txid(t)
	if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.OK || tn.txid(t) != before {
		t.Errorf("reply %+v, txid %d to %d; want OK, no write", r, before, tn.txid(t))
	}
	if n := strings.Count(tn.log.String(), `"kind":"epoch-ready"`); n != 0 {
		t.Errorf("%d epoch-ready events, want none", n)
	}
}

func TestReadyToRegisterRefusals(t *testing.T) {
	for _, c := range []struct {
		name      string
		proto     uint8
		confirm   bool
		state     string // the block's, if set
		unprepare bool
		pid       int
		want      string
	}{
		{"Starting", 2, false, "", false, os.Getpid(), authority.NotPrepared},
		{"Quarantined", 2, true, "Quarantined", false, os.Getpid(), authority.NotPrepared},
		{"unprepared", 2, true, "", true, os.Getpid(), authority.Revoked},
		{"epoch of v 1", 1, true, "", false, os.Getpid(), authority.BadRequest},
		{"other process", 2, true, "", false, os.Getpid() + 1, authority.CallerRejected},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		tn.setProto(t, epoch, c.proto)
		if c.confirm {
			_ = tn.confirm(os.Getpid(), epoch)
		}
		if c.state != "" {
			tn.setBlock(t, c.state, false)
		}
		if c.unprepare && tn.unprepare(t, testUID) != nil {
			t.Fatalf("%s: unprepare failed", c.name)
		}
		if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r := tn.readyToRegister(t.Context(), c.pid, epoch); r.Result != c.want || tn.epochOf(t, epoch).ReadyToRegister {
			t.Errorf("%s: reply %+v, ready %v; want %s, not ready", c.name, r, tn.epochOf(t, epoch).ReadyToRegister, c.want)
		}
	}
}

// The relay ends while the request waits: the check in the transaction
// refuses it.
func TestQueuedReadyRechecksRelay(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.Alive = func(proc.Identity) (bool, error) {
		was := alive
		alive = false
		return was, nil
	}
	if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.CallerRejected || tn.epochOf(t, epoch).ReadyToRegister {
		t.Errorf("reply %+v, ready %v; want %s, not ready", r, tn.epochOf(t, epoch).ReadyToRegister, authority.CallerRejected)
	}
}
