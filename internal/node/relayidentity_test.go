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
	"os"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
)

// askedFor has tn take every process as ended after the first n checks, and
// returns the identities it checked.
func (tn *testNode) askedFor(n int) *[]proc.Identity {
	var asked []proc.Identity
	tn.Alive = func(id proc.Identity) (bool, error) {
		asked = append(asked, id)
		return len(asked) <= n, nil
	}
	return &asked
}

// RetireEpoch waits for the end of the process that the epoch was
// authorized for, by its PID, start time and boot.
func TestRetireEpochWaitsForItsCaller(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.started(t, new(true))
	asked := tn.askedFor(1)
	if r := tn.retire(t.Context(), epoch); r.Result != authority.OK {
		t.Fatalf("reply %+v, want OK", r)
	}
	id := proc.Identity{PID: os.Getpid(), StartTicks: 7, BootID: testUID}
	if want := []proc.Identity{id, id}; !slices.Equal(*asked, want) {
		t.Errorf("checked %+v, want %+v", *asked, want)
	}
}

// unsettledStart returns a node whose AuthorizeStart of testUID got no
// answer to its CAS, asked by this process with start time 7.
func unsettledStart(t *testing.T) *testNode {
	t.Helper()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.lostCAS = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("first request %+v, want Unavailable", r)
	}
	return tn
}

// A request of a process that differs in its PID, start time or boot
// abandons an unsettled start once the process that asked for it has ended.
func TestUnsettledStartOfEndedCaller(t *testing.T) {
	first := proc.Identity{PID: os.Getpid(), StartTicks: 7, BootID: testUID}
	for _, id := range []proc.Identity{
		{PID: first.PID + 1, StartTicks: 7, BootID: testUID},
		{PID: first.PID, StartTicks: 8, BootID: testUID},
		{PID: first.PID, StartTicks: 7, BootID: otherUID},
	} {
		tn := unsettledStart(t)
		id.PIDNamespace = 1
		tn.Caller = func(int, int, string) (proc.Identity, error) { return id, nil }
		asked := tn.askedFor(0)
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Errorf("request of %+v: reply %+v, want Unavailable", id, r)
		}
		if want := []proc.Identity{first}; !slices.Equal(*asked, want) {
			t.Errorf("request of %+v: checked %+v, want %+v", id, *asked, want)
		}
		if open := tn.openIntents(t); len(open) != 0 || tn.block(t).State != "Prepared" {
			t.Errorf("request of %+v: intents %+v, block %s; want none, Prepared", id, open, tn.block(t).State)
		}
	}
}

// The relay of a start that its second request settled is watched: its end
// takes the block to Cleaning.
func TestSettledStartIsWatched(t *testing.T) {
	tn := unsettledStart(t)
	r := tn.authorize(t)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("second request %+v, %v", r, err)
	}
	tn.askedFor(0)
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) != "RelayEnded" || tn.block(t).State != "Cleaning" {
		t.Errorf("WatchEpochs: %v, end %q, block %s; want RelayEnded, Cleaning", err, tn.ended(t, epoch), tn.block(t).State)
	}
}

// The end of a relay leaves a block that is under another epoch by then.
func TestRelayEndOfAnotherEpoch(t *testing.T) {
	for _, st := range []string{"Starting", "Serving"} {
		tn := newTestNode(t)
		epoch, other := tn.started(t, new(true)), ids.EpochID{5}
		tn.setEpoch(t, st, other)
		if err := tn.relayEnded(t.Context(), epoch); err != nil {
			t.Fatal(err)
		}
		if b := tn.block(t); b.State != st || b.Epoch != other || tn.ended(t, epoch) != "RelayEnded" {
			t.Errorf("block %s under %v, end %q; want %s under %v, RelayEnded", b.State, b.Epoch, tn.ended(t, epoch), st, other)
		}
	}
}

// The move of a Starting block to Cleaning at its relay's end is a
// tightening, left to sync to the record.
func TestRelayEndIsTightening(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.started(t, new(true))
	before := tn.localGen(t)
	if err := tn.relayEnded(t.Context(), epoch); err != nil {
		t.Fatal(err)
	}
	if got := tn.localGen(t); got != before+1 || tn.reason(t) != "RelayEnded" {
		t.Errorf("local generation %d for %q, want %d for RelayEnded", got, tn.reason(t), before+1)
	}
}

// ReadyToRegister does not mark an epoch whose claim is revoked, also while
// the claim still holds the block, nor one that drains once the request has
// waited for the sync.
func TestReadyToRegisterRechecksClaimAndDrain(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, tn *testNode, epoch ids.EpochID)
		want   string
	}{
		{"revoked", func(t *testing.T, tn *testNode, _ ids.EpochID) { tn.setBlock(t, "Serving", true) }, authority.Revoked},
		{"draining", func(t *testing.T, tn *testNode, epoch ids.EpochID) {
			tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.Draining.Source = "ReportDraining" })
		}, authority.OK},
	} {
		tn := newTestNode(t)
		epoch := tn.serving(t, new(true))
		fc, got := tn.waitingReady(t, epoch)
		c.change(t, tn, epoch)
		if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
			t.Fatal(err)
		}
		fc.Step(requestPoll)
		if r := <-got; r.Result != c.want || tn.epochOf(t, epoch).ReadyToRegister {
			t.Errorf("%s: reply %+v, ready %t; want %s, not ready", c.name, r, tn.epochOf(t, epoch).ReadyToRegister, c.want)
		}
	}
}
