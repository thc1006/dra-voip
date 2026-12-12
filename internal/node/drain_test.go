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
	"github.com/thc1006/dra-voip/internal/state"
)

// setProto gives epoch protocol proto.
func (tn *testNode) setProto(t *testing.T, epoch ids.EpochID, proto uint8) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.Proto = proto; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
}

// serving returns testUID's epoch of protocol 2, confirmed, its relay
// alive while *alive.
func (tn *testNode) serving(t *testing.T, alive *bool) ids.EpochID {
	t.Helper()
	epoch := tn.started(t, alive)
	tn.setProto(t, epoch, 2)
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("confirm: %+v", r)
	}
	return epoch
}

// reportDraining sends ReportDraining of epoch on testUID's socket from pid.
func (tn *testNode) reportDraining(pid int, epoch ids.EpochID) authority.Reply {
	return claimSocket{tn.Node, testUID}.ReportDraining(context.Background(), authority.Caller{PID: pid}, epoch.String())
}

// ReportDraining moves the block to Draining through a tightening and
// records when; sent again, it gets OK with no second write.
func TestReportDraining(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	before, err := tn.gen(t)
	if err != nil {
		t.Fatal(err)
	}
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("first report: %+v", r)
	}
	tn.Boottime = func() int64 { return 43 }
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("second report: %+v", r)
	}
	g, err := tn.gen(t)
	if b := tn.block(t); err != nil || b.State != "Draining" || b.Epoch != epoch || g.LocalGen != before.LocalGen+1 {
		t.Errorf("block %s with epoch %v, localGen %d, %v; want Draining with %v, localGen %d", b.State, b.Epoch, g.LocalGen, err, epoch, before.LocalGen+1)
	}
	if d := tn.epochOf(t, epoch).Draining; d != (state.Draining{Boottime: 42, Source: "ReportDraining"}) {
		t.Errorf("epoch draining %+v, want at 42 from ReportDraining", d)
	}
}

// A relay still running after Unprepare cleared its holder reports its
// drain all the same (decision 4).
func TestReportDrainingAfterUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
		t.Errorf("reply %+v, want OK", r)
	}
	if b := tn.block(t); b.State != "Draining" || b.ClaimUID != "" {
		t.Errorf("block %s held by %q, want Draining without a holder", b.State, b.ClaimUID)
	}
}

// The relay ends after the first check, while the report waits for the
// local lock: the check in the transaction refuses it.
func TestQueuedReportRechecksRelay(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	tn.Alive = func(proc.Identity) (bool, error) {
		was := alive
		alive = false
		return was, nil
	}
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.CallerRejected {
		t.Errorf("reply %+v, want %s", r, authority.CallerRejected)
	}
	if b := tn.block(t); b.State != "Serving" {
		t.Errorf("block %s, want Serving", b.State)
	}
}

func TestReportDrainingRefusals(t *testing.T) {
	for _, c := range []struct {
		name    string
		proto   uint8
		confirm bool
		state   string // the block's, if set
		pid     int
		want    string
	}{
		{"Starting", 2, false, "", os.Getpid(), authority.NotPrepared},
		{"Cleaning", 2, true, "Cleaning", os.Getpid(), authority.NotPrepared},
		{"epoch of v 1", 1, true, "", os.Getpid(), authority.BadRequest},
		{"other process", 2, true, "", os.Getpid() + 1, authority.CallerRejected},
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
		if r := tn.reportDraining(c.pid, epoch); r.Result != c.want {
			t.Errorf("%s: reply %+v, want %s", c.name, r, c.want)
		}
		if b, e := tn.block(t), tn.epochOf(t, epoch); b.State == "Draining" || e.Draining != (state.Draining{}) {
			t.Errorf("%s: block %s, epoch draining %+v; want neither", c.name, b.State, e.Draining)
		}
	}
}
