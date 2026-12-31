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
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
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

// setEpoch puts testBlock in state st under epoch.
func (tn *testNode) setEpoch(t *testing.T, st string, epoch ids.EpochID) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.State, b.Epoch = st, epoch; return nil })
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

// testReport is a drain report, and testAnswer the SHA-256 of its answer,
// as state.db keeps it.
var (
	testReport = authority.Request{Seq: 7, Digest: strings.Repeat("ab", 32), Answer: "d6:result2:oke"}
	testAnswer = "7eafdd6bbda5008f8b1f95c2267b3c0fa95077f8ba95ffa616c88ca888ed57e1"
)

// sealed writes the journal of claim uid's relay, ended by the seal of
// epoch, and returns testReport with the seal's sequence number and digest.
func (tn *testNode) sealed(t *testing.T, uid string, epoch ids.EpochID) authority.Request {
	t.Helper()
	dir := filepath.Join(tn.Journal, uid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(filepath.Join(dir, files.JournalName), 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if err := j.Reserve(1); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Record{Kind: journal.Request, ID: "r1", CallID: "c1"}); err != nil {
		t.Fatal(err)
	}
	seal, err := j.Seal(epoch.String())
	if err != nil {
		t.Fatal(err)
	}
	r := testReport
	r.Seq, r.Digest = seal.Seq, hex.EncodeToString(seal.Digest[:])
	return r
}

// reportDrainComplete sends report r of epoch on testUID's socket from pid.
func (tn *testNode) reportDrainComplete(pid int, epoch ids.EpochID, r authority.Request) authority.Reply {
	r.Epoch = epoch.String()
	return claimSocket{tn.Node, testUID}.ReportDrainComplete(context.Background(), authority.Caller{PID: pid}, r)
}

// reports send each report of a drain, with testReport's values.
var reports = map[string]func(tn *testNode, pid int, epoch ids.EpochID) authority.Reply{
	authority.OpReportDraining: (*testNode).reportDraining,
	authority.OpReportDrainComplete: func(tn *testNode, pid int, epoch ids.EpochID) authority.Reply {
		return tn.reportDrainComplete(pid, epoch, testReport)
	},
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
func TestReportAfterUnprepare(t *testing.T) {
	for op, report := range reports {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		if err := tn.unprepare(t, testUID); err != nil {
			t.Fatal(err)
		}
		if r := report(tn, os.Getpid(), epoch); r.Result != authority.OK {
			t.Errorf("%s: reply %+v, want OK", op, r)
		}
		if b := tn.block(t); b.State != "Draining" || b.ClaimUID != "" {
			t.Errorf("%s: block %s held by %q, want Draining without a holder", op, b.State, b.ClaimUID)
		}
	}
}

// The relay ends after the first check, while a report waits for the
// local lock: the check in the transaction refuses it.
func TestQueuedReportRechecksRelay(t *testing.T) {
	for op, report := range reports {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		tn.Alive = func(proc.Identity) (bool, error) {
			was := alive
			alive = false
			return was, nil
		}
		if r := report(tn, os.Getpid(), epoch); r.Result != authority.CallerRejected {
			t.Errorf("%s: reply %+v, want %s", op, r, authority.CallerRejected)
		}
		if b := tn.block(t); b.State != "Serving" {
			t.Errorf("%s: block %s, want Serving", op, b.State)
		}
	}
}

func TestReportRefusals(t *testing.T) {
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
		for op, report := range reports {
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
			if r := report(tn, c.pid, epoch); r.Result != c.want {
				t.Errorf("%s, %s: reply %+v, want %s", op, c.name, r, c.want)
			}
			if b, e := tn.block(t), tn.epochOf(t, epoch); b.State == "Draining" || e.Draining != (state.Draining{}) || e.DrainReport != (state.DrainReport{}) {
				t.Errorf("%s, %s: block %s, epoch draining %+v, report %+v; want none", op, c.name, b.State, e.Draining, e.DrainReport)
			}
		}
	}
}

// A drain report of a Draining block is written once, with no tightening;
// sent again, it gets OK whatever the block's state is by then.
func TestReportDrainComplete(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("ReportDraining: %+v", r)
	}
	before, err := tn.gen(t)
	if err != nil {
		t.Fatal(err)
	}
	if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
		t.Fatalf("first report: %+v", r)
	}
	tn.Boottime = func() int64 { return 43 }
	tn.setBlock(t, "Quarantined", false)
	if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
		t.Fatalf("same report while Quarantined: %+v", r)
	}
	want := state.DrainReport{Seq: 7, Digest: testReport.Digest, Answer: testAnswer, Boottime: 42}
	if g, err := tn.gen(t); err != nil || g.LocalGen != before.LocalGen {
		t.Errorf("localGen %d, %v; want %d", g.LocalGen, err, before.LocalGen)
	}
	if e := tn.epochOf(t, epoch); e.DrainReport != want || e.Draining.Source != "ReportDraining" {
		t.Errorf("drain report %+v, draining from %q; want %+v from ReportDraining", e.DrainReport, e.Draining.Source, want)
	}
}

// A report whose ReportDraining was lost moves the Serving block to
// Draining and records both in one transaction (decision 1).
func TestReportDrainCompleteWhileServing(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	before, err := tn.gen(t)
	if err != nil {
		t.Fatal(err)
	}
	if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
		t.Fatalf("reply %+v, want OK", r)
	}
	g, err := tn.gen(t)
	if b := tn.block(t); err != nil || b.State != "Draining" || g.LocalGen != before.LocalGen+1 {
		t.Errorf("block %s, localGen %d, %v; want Draining, localGen %d", b.State, g.LocalGen, err, before.LocalGen+1)
	}
	e := tn.epochOf(t, epoch)
	if e.Draining != (state.Draining{Boottime: 42, Source: "ReportDrainComplete"}) || e.DrainReport.Seq != 7 || e.DrainReport.Boottime != 42 {
		t.Errorf("epoch draining %+v, report %+v; want both at 42, from ReportDrainComplete", e.Draining, e.DrainReport)
	}
}

// A report of other values gets BadRequest. The first of them is kept as
// evidence and puts the Draining block in Quarantined, which kills its
// relay; the report written stays (decision 1).
func TestDrainReportConflict(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	pid := relay.Process.Pid
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	if r := tn.confirm(pid, epoch); r.Result != authority.OK {
		t.Fatalf("confirm: %+v", r)
	}
	if r := tn.reportDrainComplete(pid, epoch, testReport); r.Result != authority.OK {
		t.Fatalf("first report: %+v", r)
	}
	for _, change := range []func(*authority.Request){
		func(r *authority.Request) { r.Seq = 8 },
		func(r *authority.Request) { r.Digest = strings.Repeat("cd", 32) },
		func(r *authority.Request) { r.Answer = "d6:result2:okee" },
	} {
		r := testReport
		change(&r)
		if got := tn.reportDrainComplete(pid, epoch, r); got.Result != authority.BadRequest {
			t.Errorf("report %+v: reply %+v, want %s", r, got, authority.BadRequest)
		}
	}
	first := state.DrainReport{Seq: 7, Digest: testReport.Digest, Answer: testAnswer, Boottime: 42}
	other := first
	other.Seq = 8
	if e := tn.epochOf(t, epoch); e.DrainReport != first || e.DrainConflict != other {
		t.Errorf("drain report %+v, conflict %+v; want %+v, %+v", e.DrainReport, e.DrainConflict, first, other)
	}
	if b := tn.block(t); b.State != "Quarantined" || len(tn.bqs.objs) != 1 {
		t.Fatalf("block %s, %d BlockQuarantines; want Quarantined, 1", b.State, len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; s.Reason != "DrainReportConflict" || s.BlockState != "Draining" {
			t.Errorf("reason %s from %s, want DrainReportConflict from Draining", s.Reason, s.BlockState)
		}
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// drainReported returns a node with a relay on testBlock whose drain report
// is stored, the relay's epoch and that report, which its journal fits.
func drainReported(t *testing.T) (*testNode, *exec.Cmd, ids.EpochID, authority.Request) {
	t.Helper()
	tn, relay := startedRelay(t)
	pid, epoch := relay.Process.Pid, tn.block(t).Epoch
	tn.setProto(t, epoch, 2)
	if r := tn.confirm(pid, epoch); r.Result != authority.OK {
		t.Fatalf("confirm: %+v", r)
	}
	report := tn.sealed(t, testUID, epoch)
	if r := tn.reportDrainComplete(pid, epoch, report); r.Result != authority.OK {
		t.Fatalf("first report: %+v", r)
	}
	return tn, relay, epoch, report
}

// A second, different drain report is stored, and ends the relay, also when
// the request's context has ended.
func TestDrainReportConflictContextEnded(t *testing.T) {
	tn, relay, epoch, report := drainReported(t)
	report.Seq++
	report.Epoch = epoch.String()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := claimSocket{tn.Node, testUID}.ReportDrainComplete(ctx, authority.Caller{PID: relay.Process.Pid}, report)
	if r.Result != authority.BadRequest {
		t.Errorf("reply %+v, want %s", r, authority.BadRequest)
	}
	if b, e := tn.block(t), tn.epochOf(t, epoch); b.State != "Quarantined" || e.DrainConflict.Seq != report.Seq {
		t.Errorf("block %s, conflict %+v; want Quarantined, the second report", b.State, e.DrainConflict)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// A first ConfirmStart or drain report of an epoch whose block is under
// another by now is refused, and so is a first ReadyToRegister before a
// drain. The block stays as it is.
func TestRequestAfterOtherEpoch(t *testing.T) {
	ready := func(tn *testNode, pid int, epoch ids.EpochID) authority.Reply {
		return tn.readyToRegister(context.Background(), pid, epoch)
	}
	for _, c := range []struct {
		name, state string
		ask         func(*testNode, int, ids.EpochID) authority.Reply
	}{
		{"ConfirmStart", "Starting", (*testNode).confirm},
		{"ReadyToRegister", "Serving", ready},
		{"ReportDraining", "Serving", reports[authority.OpReportDraining]},
		{"ReportDraining again", "Draining", reports[authority.OpReportDraining]},
		{"ReportDrainComplete", "Draining", reports[authority.OpReportDrainComplete]},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		tn.setProto(t, epoch, 2)
		tn.setEpoch(t, c.state, ids.EpochID{9})
		if r := c.ask(tn, os.Getpid(), epoch); r.Result != authority.NotPrepared || tn.block(t).State != c.state {
			t.Errorf("%s: reply %+v, block %s; want %s, %s", c.name, r, tn.block(t).State, authority.NotPrepared, c.state)
		}
	}
}

// An epoch is of one claim: on another claim's socket it is refused.
func TestReportOnOtherClaimsSocket(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	r := claimSocket{tn.Node, otherUID}.ReportDraining(t.Context(), authority.Caller{PID: os.Getpid()}, epoch.String())
	if r.Result != authority.CallerRejected || tn.block(t).State != "Serving" {
		t.Errorf("reply %+v, block %s; want %s, Serving", r, tn.block(t).State, authority.CallerRejected)
	}
}

// A second, different drain report of an epoch does not quarantine a block
// that drains under another one.
func TestDrainConflictAfterOtherEpoch(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if r := tn.reportDrainComplete(os.Getpid(), epoch, testReport); r.Result != authority.OK {
		t.Fatalf("first report: %+v", r)
	}
	tn.setEpoch(t, "Draining", ids.EpochID{9})
	tn.relays = nil // the relay is this process, which a quarantine kills
	other := testReport
	other.Seq++
	if r := tn.reportDrainComplete(os.Getpid(), epoch, other); r.Result != authority.BadRequest || tn.block(t).State != "Draining" {
		t.Errorf("reply %+v, block %s; want %s, Draining", r, tn.block(t).State, authority.BadRequest)
	}
}
