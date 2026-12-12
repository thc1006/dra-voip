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
	"os"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
)

// confirm sends ConfirmStart of epoch on testUID's socket from pid.
func (tn *testNode) confirm(pid int, epoch ids.EpochID) authority.Reply {
	return claimSocket{tn.Node, testUID}.ConfirmStart(context.Background(), authority.Caller{PID: pid}, epoch.String())
}

// A confirm moves the block to Serving through a tightening and confirms
// the epoch; sent again after a lost reply, it gets OK again.
func TestConfirmStartServes(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	before, err := tn.gen(t)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK {
			t.Fatalf("confirm %d: reply %+v", i, r)
		}
	}
	g, err := tn.gen(t)
	if b := tn.block(t); err != nil || b.State != "Serving" || b.Epoch != epoch || g.LocalGen != before.LocalGen+1 {
		t.Errorf("block %s with epoch %v, localGen %d, %v; want Serving with %v, localGen %d", b.State, b.Epoch, g.LocalGen, err, epoch, before.LocalGen+1)
	}
	if e := tn.epochOf(t, epoch); !e.Confirmed || e.ConfirmedBoottime != 42 {
		t.Errorf("epoch confirmed %v at %d, want at 42", e.Confirmed, e.ConfirmedBoottime)
	}
}

// A confirm written before the block drains gets OK again: a retry looks
// at the epoch's confirm, not at the block's state.
func TestConfirmAgainWhileDraining(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	_ = tn.confirm(os.Getpid(), epoch) // its reply is lost
	tn.setBlock(t, "Draining", false)
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK {
		t.Errorf("reply %+v, want OK", r)
	}
	if b := tn.block(t); b.State != "Draining" {
		t.Errorf("block %s, want Draining", b.State)
	}
}

// A confirm written before Unprepare gets OK again after it, and the
// block gets no new holder (design L278).
func TestConfirmAgainAfterUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	_ = tn.confirm(os.Getpid(), epoch) // its reply is lost
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK {
		t.Errorf("reply %+v, want OK", r)
	}
	if b := tn.block(t); b.State != "Serving" || b.ClaimUID != "" || !tn.epochOf(t, epoch).Confirmed {
		t.Errorf("block %s held by %q, epoch %+v; want Serving without a holder, confirmed", b.State, b.ClaimUID, tn.epochOf(t, epoch))
	}
}

func TestConfirmRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		ask  func(t *testing.T, tn *testNode, epoch ids.EpochID, alive *bool) authority.Reply
		want string
	}{
		{"other process", func(_ *testing.T, tn *testNode, epoch ids.EpochID, _ *bool) authority.Reply {
			return tn.confirm(os.Getpid()+1, epoch)
		}, authority.CallerRejected},
		{"relay ended", func(_ *testing.T, tn *testNode, epoch ids.EpochID, alive *bool) authority.Reply {
			*alive = false
			return tn.confirm(os.Getpid(), epoch)
		}, authority.CallerRejected},
		{"epoch never given", func(_ *testing.T, tn *testNode, _ ids.EpochID, _ *bool) authority.Reply {
			return tn.confirm(os.Getpid(), ids.EpochID{9})
		}, authority.CallerRejected},
		{"unprepared first", func(t *testing.T, tn *testNode, epoch ids.EpochID, _ *bool) authority.Reply {
			if err := tn.unprepare(t, testUID); err != nil {
				t.Fatal(err)
			}
			return tn.confirm(os.Getpid(), epoch)
		}, authority.Revoked},
		{"not Starting", func(t *testing.T, tn *testNode, epoch ids.EpochID, _ *bool) authority.Reply {
			tn.setBlock(t, "Cleaning", false)
			return tn.confirm(os.Getpid(), epoch)
		}, authority.NotPrepared},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		if r := c.ask(t, tn, epoch, &alive); r.Result != c.want {
			t.Errorf("%s: reply %+v, want %s", c.name, r, c.want)
		}
		if b := tn.block(t); b.State == "Serving" {
			t.Errorf("%s: block Serving", c.name)
		}
	}
}

// The relay ends after the first check, while the confirm waits for the
// local lock: the check in the transaction refuses it (design L279).
func TestQueuedConfirmRechecksRelay(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.Alive = func(proc.Identity) (bool, error) {
		was := alive
		alive = false
		return was, nil
	}
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.CallerRejected {
		t.Errorf("reply %+v, want %s", r, authority.CallerRejected)
	}
	if b := tn.block(t); b.State != "Starting" {
		t.Errorf("block %s, want Starting", b.State)
	}
}

// retire sends RetireEpoch of epoch on testUID's socket from this process.
func (tn *testNode) retire(ctx context.Context, epoch ids.EpochID) authority.Reply {
	return claimSocket{tn.Node, testUID}.RetireEpoch(ctx, authority.Caller{PID: os.Getpid()}, epoch.String())
}

// RetireEpoch records nothing while its caller runs through the request.
// Once the caller ends within the request, it records the end without
// WatchEpochs, and the Starting block goes to Cleaning.
func TestRetireEpochRecorded(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	ctx, cancel := context.WithTimeout(context.Background(), 3*requestPoll)
	defer cancel()
	if r := tn.retire(ctx, epoch); r.Result != authority.Unavailable || tn.ended(t, epoch) != "" || tn.block(t).State != "Starting" {
		t.Errorf("caller runs: reply %+v, end %q, block %s; want Unavailable, none, Starting", r, tn.ended(t, epoch), tn.block(t).State)
	}
	checks := 0
	tn.Alive = func(proc.Identity) (bool, error) {
		checks++
		return checks < 3, nil
	}
	r := tn.retire(context.Background(), epoch)
	if b := tn.block(t); r.Result != authority.OK || tn.ended(t, epoch) != "RelayEnded" || b.State != "Cleaning" {
		t.Errorf("caller ended: reply %+v, end %q, block %s; want OK, RelayEnded, Cleaning", r, tn.ended(t, epoch), b.State)
	}
}
