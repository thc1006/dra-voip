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
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// started authorizes testUID's relay, which runs while *alive is true.
func (tn *testNode) started(t *testing.T, alive *bool) ids.EpochID {
	t.Helper()
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	r := tn.authorize(t)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("reply %+v, %v", r, err)
	}
	tn.Alive = func(proc.Identity) (bool, error) { return *alive, nil }
	return epoch
}

// epochOf returns the epoch as state.db holds it.
func (tn *testNode) epochOf(t *testing.T, epoch ids.EpochID) state.Epoch {
	t.Helper()
	var e state.Epoch
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		e, _, err = tx.Epoch(testRecord, epoch)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// ended returns how the epoch ended, "" while it has not.
func (tn *testNode) ended(t *testing.T, epoch ids.EpochID) string {
	t.Helper()
	return tn.epochOf(t, epoch).End
}

func (tn *testNode) configDir() error {
	_, err := os.Lstat(filepath.Join(tn.Claims, testUID))
	return err
}

// restartNode forgets the relays that the node watches and starts again.
func (tn *testNode) restartNode(t *testing.T) error {
	t.Helper()
	tn.relays, tn.left = nil, nil
	return errors.Join(tn.reconcileStart(t.Context(), tn.record()), tn.rewatch(t.Context()))
}

// The relay of a record that a transfer to this machine archived, in a
// round or at a start, is killed if it runs, also by a later start. Once it
// has ended, its RelayEpoch is Ended and its config directory gone. A write
// without an answer leaves that to the next round.
func TestWatchEpochsAfterTransfer(t *testing.T) {
	for _, restarted := range []string{"never", "before", "after"} {
		tn := newServedNode(t)
		relay := sleeper(t)
		tn.Caller = func(int, int, string) (proc.Identity, error) {
			return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
		}
		alive := true
		name := tn.recorded(t, tn.started(t, &alive))
		tn.dumps = nil
		tn.transferHere()
		var err error
		if restarted != "before" {
			err = tn.reconcileRound(t.Context())
		}
		if restarted != "never" {
			err = errors.Join(err, tn.restartNode(t))
		}
		if err := errors.Join(err, tn.WatchEpochs(t.Context())); err != nil {
			t.Fatalf("restarted %s: after the transfer: %v", restarted, err)
		}
		checkKilled(t, relay)
		alive = false
		tn.res.late = true
		if err := tn.WatchEpochs(t.Context()); !errors.Is(err, context.DeadlineExceeded) || len(tn.relays) != 1 {
			t.Errorf("restarted %s: write without an answer: %v, %d relays watched; want it returned and 1", restarted, err, len(tn.relays))
		}
		if err := tn.WatchEpochs(t.Context()); err != nil || len(tn.relays) != 0 {
			t.Errorf("restarted %s: %v, %d relays still watched", restarted, err, len(tn.relays))
		}
		re, err := tn.res.Get(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		if s := re.Status.Node; s.Phase != "Ended" || s.EndReason != "TransferInit" {
			t.Errorf("restarted %s: RelayEpoch %s for %q, want Ended for TransferInit", restarted, s.Phase, s.EndReason)
		}
		if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("restarted %s: config directory: %v", restarted, err)
		}
		if tn.servers[testUID] != nil {
			t.Errorf("restarted %s: the claim's socket is still served", restarted)
		}
	}
}

// An archived epoch whose RelayEpoch's name was not recorded has it Ended
// under either name it may have.
func TestArchivedEpochUnnamed(t *testing.T) {
	for _, long := range []bool{false, true} {
		tn := newServedNode(t)
		alive := false
		epoch := tn.started(t, &alive)
		old, name := tn.recorded(t, epoch), v1alpha1.RelayEpochName(tn.NodeName, testBlock, epoch.String(), long)
		tn.res.mu.Lock()
		re := tn.res.objs[old]
		delete(tn.res.objs, old)
		re.Name, tn.res.objs[name] = name, re
		tn.res.mu.Unlock()
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.RelayEpoch = ""; return nil })
		})
		tn.dumps = nil
		tn.transferHere()
		if err := errors.Join(err, tn.reconcileRound(t.Context()), tn.WatchEpochs(t.Context())); err != nil {
			t.Fatal(err)
		}
		if re, err := tn.res.Get(t.Context(), name); err != nil || re.Status.Node.Phase != "Ended" {
			t.Errorf("long name %t: phase %q, %v; want Ended", long, re.Status.Node.Phase, err)
		}
	}
}

// A round that cannot remove the config directory of an archived relay, or
// read its RelayEpoch, leaves the rest to the next one, which looks for the
// RelayEpoch under both of its names. Its end is written once.
func TestWatchEpochsAfterTransferRetries(t *testing.T) {
	tn := newServedNode(t)
	alive := false
	epoch := tn.started(t, &alive)
	first := tn.recorded(t, epoch)
	second := v1alpha1.RelayEpochName(tn.NodeName, testBlock, epoch.String(), true)
	tn.res.mu.Lock()
	tn.res.objs[second] = tn.res.objs[first]
	tn.res.objs[second].Name = second
	delete(tn.res.objs, first)
	tn.res.mu.Unlock()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.RelayEpoch = ""; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.dumps = nil
	tn.transferHere()
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}

	claims, unread := tn.Claims, errors.New("no answer")
	tn.Claims = filepath.Join(claims, "none")
	if err := tn.WatchEpochs(t.Context()); !errors.Is(err, os.ErrNotExist) || len(tn.relays) != 1 {
		t.Errorf("no claims directory: %v, %d relays watched; want it returned and 1", err, len(tn.relays))
	}
	tn.Claims, tn.res.getErr = claims, unread
	if err := tn.WatchEpochs(t.Context()); !errors.Is(err, unread) || len(tn.relays) != 1 {
		t.Errorf("RelayEpoch not read: %v, %d relays watched; want it returned and 1", err, len(tn.relays))
	}
	if err := tn.WatchEpochs(t.Context()); err != nil || len(tn.relays)+len(tn.left) != 0 {
		t.Errorf("%v, %d relays and %d archived epochs still watched", err, len(tn.relays), len(tn.left))
	}
	if err := errors.Join(tn.restartNode(t), tn.WatchEpochs(t.Context())); err != nil {
		t.Errorf("after a restart: %v", err)
	}
	if re, err := tn.res.Get(t.Context(), second); err != nil || re.Status.Node.Phase != "Ended" || tn.res.updates != 1 {
		t.Errorf("phase %q, %v, %d status writes; want Ended and 1", re.Status.Node.Phase, err, tn.res.updates)
	}
}

// A transfer that cannot check the relay of the record it archives kills
// the holders of the blocks' ports and does not initialize the record. The
// next round does.
func TestTransferArchivedUnchecked(t *testing.T) {
	tn := newServedNode(t)
	relay := tn.relayOnGate(t)
	tn.transferHere()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		epoch := ids.EpochID{9}
		e := state.Epoch{Block: testBlock, ClaimUID: testUID, CallerPID: uint32(os.Getpid()), CallerStart: 7, BootID: testUID}
		return errors.Join(tx.AddEpoch(testRecord, epoch, e),
			tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.Epoch = epoch; return nil }))
	})
	if err != nil {
		t.Fatal(err)
	}
	alive, unread := tn.Alive, errors.New("stat not read")
	tn.Alive = func(proc.Identity) (bool, error) { return false, unread }
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, unread) || tn.record().Status.WriterIncarnation != 1 {
		t.Errorf("round: %v, record written by incarnation %d; want %v and 1", err, tn.record().Status.WriterIncarnation, unread)
	}
	checkKilled(t, relay)
	tn.Alive = alive
	tn.setDumps(nil)
	if err := tn.reconcileRound(t.Context()); err != nil || tn.record().Status.WriterIncarnation != 2 {
		t.Errorf("next round: %v, record written by incarnation %d; want 2", err, tn.record().Status.WriterIncarnation)
	}
}

// An epoch whose end was recorded before the transfer keeps its own end
// reason.
func TestWatchEpochsAfterTransferKeepsEnd(t *testing.T) {
	tn := newServedNode(t)
	alive := false
	name := tn.recorded(t, tn.started(t, &alive))
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.dumps = nil
	tn.transferHere()
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.WatchEpochs(t.Context())); err != nil {
		t.Fatal(err)
	}
	re, err := tn.res.Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if s := re.Status.Node; s.Phase != "Ended" || s.EndReason != "RelayEnded" {
		t.Errorf("RelayEpoch %s for %q, want Ended for RelayEnded", s.Phase, s.EndReason)
	}
}

// A RelayEpoch of the same name that holds another epoch stays as it is.
func TestWatchEpochsAfterTransferOtherEpoch(t *testing.T) {
	tn := newServedNode(t)
	alive := false
	name := tn.recorded(t, tn.started(t, &alive))
	tn.dumps = nil
	tn.transferHere()
	tn.res.mu.Lock()
	tn.res.objs[name].Spec.Epoch = ids.EpochID{9}.String()
	tn.res.mu.Unlock()
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.WatchEpochs(t.Context())); err != nil || len(tn.relays) != 0 {
		t.Fatalf("%v, %d relays still watched", err, len(tn.relays))
	}
	if re, err := tn.res.Get(t.Context(), name); err != nil || re.Status.Node.Phase != "" {
		t.Errorf("phase %q, %v; want none", re.Status.Node.Phase, err)
	}
}

// The PID of an earlier boot's archived relay may be another process's by
// now. That process is not read, and the RelayEpoch is Ended.
func TestArchivedEpochOfEarlierBoot(t *testing.T) {
	tn := newServedNode(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: os.Getpid(), StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	name := tn.recorded(t, tn.started(t, &alive))
	tn.Alive = func(id proc.Identity) (bool, error) {
		if id.PIDNamespace != 0 {
			return false, errors.New("permission denied")
		}
		return false, nil
	}
	tn.dumps = nil
	tn.reboot(t)
	tn.transferHere()
	if err := errors.Join(tn.restartNode(t), tn.WatchEpochs(t.Context())); err != nil {
		t.Fatal(err)
	}
	if re, err := tn.res.Get(t.Context(), name); err != nil || re.Status.Node.Phase != "Ended" {
		t.Errorf("phase %q, %v; want Ended", re.Status.Node.Phase, err)
	}
}

// rewatch returns the error for an archived relay of this boot that cannot be
// checked, and still watches the relay of the new record, as its block's last.
func TestRewatchArchivedUnchecked(t *testing.T) {
	tn := newServedNode(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: os.Getpid(), StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	tn.started(t, &alive)
	tn.dumps = nil
	tn.transferHere()
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	current := ids.EpochID{9}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.Epoch{Block: testBlock, ClaimUID: testUID, CallerPID: uint32(os.Getpid()), CallerStart: 8, BootID: testUID}
		return errors.Join(tx.AddEpoch(testRecord, current, e),
			tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.Epoch = current; return nil }))
	})
	if err != nil {
		t.Fatal(err)
	}
	unread := errors.New("stat not read")
	tn.Alive = func(id proc.Identity) (bool, error) {
		if id.StartTicks == 7 {
			return false, unread
		}
		return true, nil
	}
	tn.relays = nil
	if err := tn.rewatch(t.Context()); !errors.Is(err, unread) {
		t.Errorf("rewatch: %v, want %v", err, unread)
	}
	if got := tn.relays[current].StartTicks; got != 8 {
		t.Errorf("current relay watched with start time %d, want 8", got)
	}
	if got := tn.rtp[testBlock].epoch; got != current {
		t.Errorf("the block's RTP totals are of epoch %v, want %v", got, current)
	}
}

// A claim that the new record uses keeps its config directory and socket
// when a later start ends its archived epoch again.
func TestArchivedEpochOfUsedClaim(t *testing.T) {
	tn := newServedNode(t)
	alive := false
	tn.started(t, &alive)
	tn.dumps = nil
	tn.transferHere()
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.WatchEpochs(t.Context()), os.Mkdir(filepath.Join(tn.Claims, testUID), 0o700)); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.ClaimUID = testUID; return nil })
	})
	if err := errors.Join(err, tn.restartNode(t), tn.serve(testUID)); err != nil || len(tn.relays) != 1 {
		t.Fatalf("restart: %v, %d relays watched; want 1", err, len(tn.relays))
	}
	if err := errors.Join(tn.WatchEpochs(t.Context()), tn.configDir()); err != nil || len(tn.relays) != 0 {
		t.Errorf("%v, %d relays watched; want none and the config directory kept", err, len(tn.relays))
	}
	if tn.servers[testUID] == nil {
		t.Error("the claim's socket is no longer served")
	}
}

// The relay ends before Unprepare: its epoch retires and the block goes
// to Cleaning, and the config directory waits for Unprepare.
func TestRelayEndBeforeUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.WatchEpochs(context.Background()); err != nil || tn.ended(t, epoch) != "" || tn.block(t).State != "Starting" {
		t.Fatalf("relay alive: %v, end %q, block %s", err, tn.ended(t, epoch), tn.block(t).State)
	}
	alive = false
	if err := tn.WatchEpochs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); tn.ended(t, epoch) != "RelayEnded" || b.State != "Cleaning" || b.ClaimUID != testUID {
		t.Errorf("end %q, block %s held by %q; want RelayEnded, Cleaning, held", tn.ended(t, epoch), b.State, b.ClaimUID)
	}
	if err := tn.configDir(); err != nil {
		t.Errorf("config directory: %v", err)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config directory after Unprepare: %v", err)
	}
}

// The relay ends after Unprepare, which kept its config directory and the
// stored files: they and the socket go when the epoch retires.
func TestRelayEndAfterUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil || tn.configDir() != nil {
		t.Fatalf("Unprepare: %v, config directory %v", err, tn.configDir())
	}
	alive = false
	if err := tn.WatchEpochs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) || len(tn.servers) != 0 {
		t.Errorf("config directory %v, servers %v; want both gone", err, tn.servers)
	}
	if b := tn.block(t); tn.ended(t, epoch) != "RelayEnded" || b.State != "Cleaning" {
		t.Errorf("end %q, block %s; want RelayEnded, Cleaning", tn.ended(t, epoch), b.State)
	}
	if len(tn.relays) != 0 {
		t.Errorf("relays %v still watched", tn.relays)
	}
	if n := tn.storedFiles(t); n != 0 {
		t.Errorf("%d stored files of the claim, want 0", n)
	}
}

// A crash after the end of a relay is committed, past Unprepare, and
// before its config directory goes, leaves the directory to the next
// start, whose scan moves it to the archive (decision 22).
func TestRelayEndCrashBeforeConfigRemoval(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) == "" {
		t.Fatalf("WatchEpochs: %v, end %q", err, tn.ended(t, epoch))
	}
	// Only files change after the commit: put back what it removed.
	dir := filepath.Join(tn.Claims, testUID)
	if err := errors.Join(os.Mkdir(dir, 0o755), os.WriteFile(filepath.Join(dir, "endpoint.json"), []byte("{}\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	tn.relays = nil
	arch, err := tn.archiveOrphans(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(arch, testUID, "endpoint.json")); err != nil || !errors.Is(tn.configDir(), os.ErrNotExist) {
		t.Errorf("archived %v, config directory %v; want it moved to the archive", err, tn.configDir())
	}
}

// A relay that ends after its confirm was written may have served calls:
// its block, Serving or Draining, goes to Quarantined, with a
// BlockQuarantine (design L280).
func TestRelayEndAfterConfirm(t *testing.T) {
	for _, st := range []string{"Serving", "Draining"} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK {
			t.Fatalf("confirm: %+v", r)
		}
		tn.setBlock(t, st, false)
		alive = false
		if err := tn.WatchEpochs(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b := tn.block(t); tn.ended(t, epoch) != "UnplannedEnd" || b.State != "Quarantined" || len(tn.bqs.objs) != 1 {
			t.Fatalf("%s: end %q, block %s, %d BlockQuarantines; want UnplannedEnd, Quarantined, 1", st, tn.ended(t, epoch), b.State, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "UnplannedEnd" || s.BlockState != st {
				t.Errorf("reason %s from %s, want UnplannedEnd from %s", s.Reason, s.BlockState, st)
			}
		}
	}
}

// A relay ends as planned once its drain report is written: the node does
// not see its exit code, so a relay whose OK was lost ends so too, and a
// new boot that shows its end does not change that. Its block goes to
// Cleaning. A Draining relay without a report ends unplanned (decision 1).
func TestDrainedRelayEnd(t *testing.T) {
	for _, c := range []struct {
		name                     string
		draining, report, reboot bool
		state, end               string
	}{
		{"report, its OK lost", true, true, false, "Cleaning", "PlannedEnd"},
		{"report while Serving", false, true, false, "Cleaning", "PlannedEnd"},
		{"no report", true, false, false, "Quarantined", "UnplannedEnd"},
		{"report, new boot", true, true, true, "Cleaning", "PlannedEnd"},
		{"no report, new boot", true, false, true, "Quarantined", "BootChange"},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		if c.draining {
			_ = tn.reportDraining(os.Getpid(), epoch)
		}
		// A journal with two records is archived with the end, planned or not.
		report := tn.sealed(t, testUID, epoch)
		if c.report {
			_ = tn.reportDrainComplete(os.Getpid(), epoch, report)
		}
		alive = false
		var err error
		if c.reboot {
			tn.relays = nil
			tn.reboot(t)
			err = tn.rewatch(t.Context())
		} else {
			err = tn.WatchEpochs(t.Context())
		}
		if b := tn.block(t); err != nil || b.State != c.state || tn.ended(t, epoch) != c.end {
			t.Errorf("%s: %v, block %s, end %q; want %s, %s", c.name, err, b.State, tn.ended(t, epoch), c.state, c.end)
		}
		if seq := tn.epochOf(t, epoch).JournalSeq; seq != 2 {
			t.Errorf("%s: journal's last sequence number %d archived, want 2", c.name, seq)
		}
		if c.state == "Cleaning" && (tn.reason(t) != "PlannedEnd" || len(tn.bqs.objs) != 0) {
			t.Errorf("%s: moved for %s with %d BlockQuarantines, want PlannedEnd with none", c.name, tn.reason(t), len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != c.end || s.BlockState != "Draining" {
				t.Errorf("%s: reason %s from %s, want %s from Draining", c.name, s.Reason, s.BlockState, c.end)
			}
		}
	}
}

// The end of a relay does not hold the records of its journal in memory.
func TestJournalSeqMemory(t *testing.T) {
	n := &Node{Journal: t.TempDir()}
	dir := filepath.Join(n.Journal, testUID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(filepath.Join(dir, files.JournalName), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	want := uint64(0)
	for ; j.Reserve(1) == nil; want++ {
		if err := j.Append(journal.Record{Kind: journal.Request}); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	seq := n.journalSeq(testUID)
	runtime.ReadMemStats(&after)
	if seq != want {
		t.Errorf("last sequence number %d, want %d", seq, want)
	}
	if b := after.TotalAlloc - before.TotalAlloc; b > 1<<20 {
		t.Errorf("journalSeq allocated %d bytes for %d records", b, want)
	}
}

// The end of a relay is archived with the last record of its journal that
// reads in order: a damaged last one is left out, and a missing journal has 0.
func TestJournalSeqDamaged(t *testing.T) {
	n := &Node{Journal: t.TempDir()}
	if got := n.journalSeq(testUID); got != 0 {
		t.Errorf("no journal: last sequence number %d, want 0", got)
	}
	path := filepath.Join(n.Journal, testUID, files.JournalName)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	for range 3 {
		if err := errors.Join(j.Reserve(1), j.Append(journal.Record{Kind: journal.Request, CallID: "c1"})); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := n.journalSeq(testUID); got != 3 {
		t.Errorf("whole journal: last sequence number %d, want 3", got)
	}
	b[len(bytes.TrimRight(b, "\x00"))-1] ^= 1
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := n.journalSeq(testUID); got != 2 {
		t.Errorf("last record damaged: last sequence number %d, want 2", got)
	}
}

// A report that another one contradicted does not make the end planned:
// the block stays Quarantined.
func TestContradictedRelayEnd(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	_ = tn.reportDrainComplete(os.Getpid(), epoch, testReport)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error {
			e.DrainConflict = e.DrainReport
			e.DrainConflict.Seq++
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.setBlock(t, "Quarantined", false)
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Quarantined" || tn.ended(t, epoch) != "UnplannedEnd" {
		t.Errorf("block %s, end %q; want Quarantined, UnplannedEnd", b.State, tn.ended(t, epoch))
	}
}

// A second drain report that the epoch holds is told by the block's
// quarantine, not by the end.
func TestStoredConflictEnd(t *testing.T) {
	tn, relay, epoch, report := drainReported(t)
	report.Seq++
	if r := tn.reportDrainComplete(relay.Process.Pid, epoch, report); r.Result != authority.BadRequest {
		t.Fatalf("second report: %+v, want %s", r, authority.BadRequest)
	}
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reason, end := tn.reason(t), tn.ended(t, epoch); reason != "DrainReportConflict" || end != "UnplannedEnd" {
		t.Errorf("quarantine %s, end %s; want DrainReportConflict, UnplannedEnd", reason, end)
	}
}

// The end of a relay whose second drain report was not stored stays a
// conflict when it is recorded again.
func TestRelayEndAgainKeepsEnd(t *testing.T) {
	tn, relay, epoch, report := drainReported(t)
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	report.Seq++
	if r := tn.reportDrainComplete(relay.Process.Pid, epoch, report); r.Result != authority.Unavailable {
		t.Fatalf("second report: %+v, want %s", r, authority.Unavailable)
	}
	tn.Ledger.frozen = time.Time{}
	checkKilled(t, relay)
	for range 2 {
		if err := tn.relayEnded(t.Context(), epoch); err != nil || tn.ended(t, epoch) != "DrainReportConflict" {
			t.Errorf("%v, end %s; want DrainReportConflict", err, tn.ended(t, epoch))
		}
	}
}

// A report that the relay's journal does not end with makes no planned
// end: the block goes to Quarantined.
func TestJournalContradictsReport(t *testing.T) {
	other, err := ids.ParseEpochID(strings.Repeat("f", 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		report func(t *testing.T, tn *testNode, epoch ids.EpochID) authority.Request
	}{
		{"other sequence number", func(t *testing.T, tn *testNode, epoch ids.EpochID) authority.Request {
			r := tn.sealed(t, testUID, epoch)
			r.Seq++
			return r
		}},
		{"other digest", func(t *testing.T, tn *testNode, epoch ids.EpochID) authority.Request {
			r := tn.sealed(t, testUID, epoch)
			r.Digest = testReport.Digest
			return r
		}},
		{"seal of another epoch", func(t *testing.T, tn *testNode, _ ids.EpochID) authority.Request { return tn.sealed(t, testUID, other) }},
		{"no journal", func(*testing.T, *testNode, ids.EpochID) authority.Request { return testReport }},
		// The relay may leave a FIFO, which would block a read, or a link.
		{"FIFO", func(t *testing.T, tn *testNode, epoch ids.EpochID) authority.Request {
			r := tn.sealed(t, testUID, epoch)
			path := filepath.Join(tn.Journal, testUID, files.JournalName)
			if err := errors.Join(os.Remove(path), syscall.Mkfifo(path, 0o600)); err != nil {
				t.Fatal(err)
			}
			return r
		}},
		{"link", func(t *testing.T, tn *testNode, epoch ids.EpochID) authority.Request {
			r := tn.sealed(t, testUID, epoch)
			path := filepath.Join(tn.Journal, testUID, files.JournalName)
			if err := errors.Join(os.Rename(path, path+".real"), os.Symlink(path+".real", path)); err != nil {
				t.Fatal(err)
			}
			return r
		}},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		if r := tn.reportDrainComplete(os.Getpid(), epoch, c.report(t, tn, epoch)); r.Result != authority.OK {
			t.Fatalf("%s: drain report %+v", c.name, r)
		}
		alive = false
		// A read that blocks on the FIFO fails here, not at go test's timeout.
		done := make(chan error, 1)
		go func() { done <- tn.WatchEpochs(t.Context()) }()
		var err error
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: WatchEpochs still runs after 5 s", c.name)
		}
		if err != nil || tn.block(t).State != "Quarantined" || tn.ended(t, epoch) != "DrainReportConflict" {
			t.Errorf("%s: %v, block %s, end %q; want Quarantined, DrainReportConflict", c.name, err, tn.block(t).State, tn.ended(t, epoch))
		}
		if len(tn.bqs.objs) != 1 {
			t.Errorf("%s: %d BlockQuarantines, want 1", c.name, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "DrainReportConflict" || s.BlockState != "Draining" {
				t.Errorf("%s: reason %s from %s, want DrainReportConflict from Draining", c.name, s.Reason, s.BlockState)
			}
		}
	}
}

// unprepared leaves testBlock in Cleaning, never authorized.
func (tn *testNode) unprepared(t *testing.T) {
	t.Helper()
	tn.mustPrepare(t)
	if err := tn.unprepare(t, testUID); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("Unprepare: %v, block %s", err, tn.block(t).State)
	}
}

// Cleaning waits for a scan clear of the block's ports and for the media
// counter, and then records the counter as Cooling's base.
func TestCleaningToCooling(t *testing.T) {
	tn := newTestNode(t)
	tn.unprepared(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 9)}
	if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("socket on gateIngress: %v, block %s", err, tn.block(t).State)
	}
	tn.dumps = nil
	tn.Media = func(context.Context, string) (MediaCount, error) { return MediaCount{}, errors.New("no table") }
	if err := tn.Clean(context.Background()); err == nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("no counter: %v, block %s", err, tn.block(t).State)
	}
	tn.Media = func(_ context.Context, block string) (MediaCount, error) {
		if block != testBlock {
			t.Errorf("counter of %s", block)
		}
		return MediaCount{Packets: 5, Handle: 9, Table: 3}, nil
	}
	if err := tn.Clean(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cooling" || b.CoolingBase != 5 || b.CoolingCounter != 9 || b.CoolingTable != 3 {
		t.Errorf("block %s with base %d of counter %d in table %d, want Cooling with 5 of 9 in 3", b.State, b.CoolingBase, b.CoolingCounter, b.CoolingTable)
	}
}

// Many sockets of another address on the media ports do not keep a
// Cleaning block from Cooling.
func TestCleaningIgnoresOtherAddress(t *testing.T) {
	requireDiag(t)
	lockScanPorts(t)
	tn := newTestNode(t)
	first := freeMedia(t)
	block := addBlockOf(t, tn, endpoint.BuildAuthority, int(first-20000)/256)
	if err := tn.commitBlockState(t.Context(), block, func(*ledgerTx, state.BlockRecord) (string, error) { return "Cleaning", nil }); err != nil {
		t.Fatal(err)
	}
	tn.DumpPorts = sockdiag.ReadPorts
	bindUDP(t, netip.MustParseAddr("127.77.0.2"), 12, first, first+255)
	tn.Media = func(context.Context, string) (MediaCount, error) {
		return MediaCount{Packets: 5, Handle: 9, Table: 3}, nil
	}
	err := tn.Clean(t.Context())
	if b, _ := tn.stored(t, block); err != nil || b.State != "Cooling" {
		t.Errorf("Clean: %v, block %s, want Cooling", err, b.State)
	}
}

// A scan of any of the block's ports that stays incomplete keeps it in
// Cleaning, though it shows no live socket.
func TestCleaningWaitsForScans(t *testing.T) {
	for name, port := range map[string]uint16{"media": 20000, "gateIngress": 25001, "relayBackend": 26001} {
		tn := newTestNode(t)
		tn.unprepared(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}, sockdiag.TCP: {}}
		tn.DumpPorts = func(_ context.Context, _ sockdiag.Proto, _ netip.Addr, first, _ uint16) (sockdiag.Dump, error) {
			return sockdiag.Dump{Complete: first != port}, nil
		}
		tn.Media = media(5)
		if err := tn.Clean(t.Context()); err != nil || tn.block(t).State != "Cleaning" {
			t.Errorf("%s: %v, block %s, want Cleaning", name, err, tn.block(t).State)
		}
	}
}

// A block that leaves Cleaning for Quarantined after its scans stays there.
func TestCleaningQuarantinedMeanwhile(t *testing.T) {
	tn := newTestNode(t)
	tn.unprepared(t)
	tn.Media = func(context.Context, string) (MediaCount, error) {
		tn.setBlock(t, "Quarantined", false)
		return MediaCount{Packets: 5, Handle: 9, Table: 3}, nil
	}
	if err := tn.Clean(t.Context()); err != nil || tn.block(t).State != "Quarantined" {
		t.Errorf("Clean: %v, block %s, want Quarantined", err, tn.block(t).State)
	}
}

// A block whose relay has not ended stays in Cleaning.
func TestCleaningNeedsEpochRetired(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	tn.started(t, &alive)
	tn.setBlock(t, "Cleaning", false)
	if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("relay alive: %v, block %s", err, tn.block(t).State)
	}
	alive, tn.dumps = false, nil
	if err := tn.WatchEpochs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != "Cooling" {
		t.Errorf("relay ended: %v, block %s, want Cooling", err, tn.block(t).State)
	}
}

// Past 120 s in one boot, Cleaning ends in Quarantined.
func TestCleaningDeadline120s(t *testing.T) {
	tn := newTestNode(t)
	tn.unprepared(t)
	// A socket on its gateIngress keeps the block in Cleaning.
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 9)}
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{CleaningDeadline, "Cleaning"}, {CleaningDeadline + time.Nanosecond, "Quarantined"}} {
		tn.Boottime = func() int64 { return 42 + int64(c.after) }
		if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != c.want {
			t.Errorf("after %v: %v, block %s, want %s", c.after, err, tn.block(t).State, c.want)
		}
	}
}

// In a later boot the deadline starts again from the first look.
func TestCleaningDeadlineNewBoot(t *testing.T) {
	tn := newTestNode(t)
	tn.unprepared(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 9)}
	tn.reboot(t)
	first := int64(time.Hour)
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{0, "Cleaning"}, {CleaningDeadline, "Cleaning"}, {CleaningDeadline + time.Nanosecond, "Quarantined"}} {
		tn.Boottime = func() int64 { return first + int64(c.after) }
		if err := tn.Clean(t.Context()); err != nil || tn.block(t).State != c.want {
			t.Errorf("%v after the first look: %v, block %s, want %s", c.after, err, tn.block(t).State, c.want)
		}
	}
}

// media reads packets from counter 9 in table 3.
func media(packets uint64) func(context.Context, string) (MediaCount, error) {
	return func(context.Context, string) (MediaCount, error) {
		return MediaCount{Packets: packets, Handle: 9, Table: 3}, nil
	}
}

// The block of a confirmed epoch leaves Cleaning once its media counter
// read the same for QuietWindow from the first read, which then is
// Cooling's base.
func TestCleaningQuietWindow(t *testing.T) {
	tn := newTestNode(t)
	tn.drained(t, "")
	tn.Media = media(5)
	for _, s := range []struct {
		after time.Duration
		want  string
	}{{0, "Cleaning"}, {QuietWindow - time.Nanosecond, "Cleaning"}, {QuietWindow, "Cooling"}} {
		tn.Boottime = func() int64 { return 42 + int64(s.after) }
		if got := tn.cleaned(t); got != s.want {
			t.Fatalf("block %s %v after the first read, want %s", got, s.after, s.want)
		}
	}
	if b := tn.block(t); b.CoolingBase != 5 || b.CoolingCounter != 9 || b.CoolingTable != 3 {
		t.Errorf("base %d of counter %d in table %d, want 5 of 9 in 3", b.CoolingBase, b.CoolingCounter, b.CoolingTable)
	}
}

// Another count of the media counter in the quiet window of a confirmed
// epoch, even at its last moment, is conflicting evidence (design L711).
func TestCleaningQuietWindowConflict(t *testing.T) {
	for _, c := range []struct {
		name string
		at   time.Duration
		read MediaCount
	}{
		{"inbound packet", QuietWindow - time.Nanosecond, MediaCount{Packets: 6, Handle: 9, Table: 3}},
		{"count below the base", QuietWindow / 2, MediaCount{Packets: 4, Handle: 9, Table: 3}},
	} {
		tn := newTestNode(t)
		tn.drained(t, "")
		tn.Media = media(5)
		if got := tn.cleaned(t); got != "Cleaning" {
			t.Fatalf("%s: block %s at the first read, want Cleaning", c.name, got)
		}
		tn.Boottime = func() int64 { return 42 + int64(c.at) }
		tn.Media = func(context.Context, string) (MediaCount, error) { return c.read, nil }
		if got := tn.cleaned(t); got != "Quarantined" || tn.reason(t) != "CleaningEvidenceConflict" {
			t.Errorf("%s: block %s for %q, want Quarantined for CleaningEvidenceConflict", c.name, got, tn.reason(t))
		}
	}
}

// The log has each quiet window's start and why it started, also after a
// reboot, and the read that moved its counter before the quarantine.
func TestCleaningQuietWindowEvents(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.drained(t, "")
	for _, s := range []struct {
		read   MediaCount
		floor  int64
		reboot bool
	}{
		{MediaCount{Packets: 5, Handle: 9, Table: 3}, 100, false},
		{MediaCount{Packets: 5, Handle: 10, Table: 3}, 50, false},
		{MediaCount{Packets: 5, Handle: 10, Table: 3}, 0, true},
		{MediaCount{Packets: 7, Handle: 10, Table: 3}, 0, false},
	} {
		if s.reboot {
			tn.reboot(t)
		}
		if _, err := tn.quiet(t.Context(), testBlock, epoch, s.read, s.floor); err != nil {
			t.Fatal(err)
		}
	}
	log := tn.log.String()
	data := `"data":{"base":5,"block":"` + testBlock + `","epoch":"` + epoch.String()
	for _, want := range []string{data + `","floor":100,"handle":9,"restart":"first","start":42,"table":3}}`,
		data + `","floor":100,"handle":10,"restart":"counter","start":42,"table":3}}`,
		// CLOCK_MONOTONIC starts again with the boot, and so does the floor.
		data + `","floor":0,"handle":10,"restart":"boot","start":42,"table":3}}`} {
		if strings.Count(log, `"kind":"quiet-window"`) != 3 || !strings.Contains(log, `"kind":"quiet-window",`+want) {
			t.Errorf("events %q, want three quiet-window events, one with %s", log, want)
		}
	}
	moved := `"kind":"quiet-moved",` + data + `","read":7}}`
	if i := strings.Index(log, moved); i < 0 || i > strings.Index(log, `"to":"Quarantined"`) {
		t.Errorf("events %q, want %s before the quarantine", log, moved)
	}
}

// A counter or table made again in the quiet window starts it again from
// the new read, whatever its count (decision 17).
func TestCleaningQuietWindowNewHandle(t *testing.T) {
	for _, c := range []struct {
		name string
		read MediaCount
	}{
		{"counter made again", MediaCount{Packets: 5, Handle: 10, Table: 3}},
		{"counter made again from 0", MediaCount{Packets: 0, Handle: 10, Table: 3}},
		{"table made again", MediaCount{Packets: 5, Handle: 9, Table: 4}},
	} {
		tn := newTestNode(t)
		tn.drained(t, "")
		for _, s := range []struct {
			after time.Duration
			read  MediaCount
			want  string
		}{
			{0, MediaCount{Packets: 5, Handle: 9, Table: 3}, "Cleaning"},
			{QuietWindow / 2, c.read, "Cleaning"},
			{QuietWindow, c.read, "Cleaning"},
			{QuietWindow*3/2 - time.Nanosecond, c.read, "Cleaning"},
			{QuietWindow * 3 / 2, c.read, "Cooling"},
		} {
			tn.Boottime = func() int64 { return 42 + int64(s.after) }
			tn.Media = func(context.Context, string) (MediaCount, error) { return s.read, nil }
			if got := tn.cleaned(t); got != s.want {
				t.Fatalf("%s: block %s %v after the first read, want %s", c.name, got, s.after, s.want)
			}
		}
		if b := tn.block(t); b.CoolingBase != c.read.Packets || b.CoolingCounter != c.read.Handle || b.CoolingTable != c.read.Table {
			t.Errorf("%s: base %d of counter %d in table %d, want %+v", c.name, b.CoolingBase, b.CoolingCounter, b.CoolingTable, c.read)
		}
	}
}

// A new boot made the counter again: the quiet window starts again from
// the new boot's first read.
func TestCleaningQuietWindowNewBoot(t *testing.T) {
	tn := newTestNode(t)
	tn.drained(t, "")
	tn.Media = media(5)
	tn.cleaned(t)
	tn.reboot(t)
	tn.Media = media(0)
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("block %s at the new boot's first read, want Cleaning", got)
	}
	tn.Boottime = func() int64 { return 42 + int64(QuietWindow) }
	if got := tn.cleaned(t); got != "Cooling" || tn.block(t).CoolingBase != 0 {
		t.Errorf("block %s with base %d, want Cooling with 0", got, tn.block(t).CoolingBase)
	}
}

// The quiet window is the epoch's own: the block's next epoch starts its
// window from its first read, whatever the last one read.
func TestCleaningQuietWindowNextEpoch(t *testing.T) {
	tn := newTestNode(t)
	ctx := t.Context()
	boot := int64(42)
	tn.Boottime = func() int64 { return boot }
	tn.drained(t, "")
	tn.Media = media(5)
	tn.cleaned(t)
	boot += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" {
		t.Fatalf("first epoch: block %s, want Cooling", got)
	}
	boot += int64(CoolingTime)
	if err := errors.Join(tn.unprepare(t, testUID), tn.FinishCooling(ctx)); err != nil || tn.block(t).State != "Available" {
		t.Fatalf("first epoch: %v, block %s, want Available", err, tn.block(t).State)
	}
	const next = "7c1e2d4c-5b6a-4978-8c9d-0e1f2a3b4c5e"
	if _, err := tn.prepareClaim(t, testClaim(next)); err != nil {
		t.Fatal(err)
	}
	alive := true
	tn.Alive = func(proc.Identity) (bool, error) { return alive, nil }
	s, caller := claimSocket{tn.Node, next}, authority.Caller{PID: os.Getpid()}
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	r := s.AuthorizeStart(ctx, caller, 2)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("authorize: %+v, %v", r, err)
	}
	report := tn.sealed(t, next, epoch)
	report.Epoch = epoch.String()
	if c, d := s.ConfirmStart(ctx, caller, epoch.String()), s.ReportDrainComplete(ctx, caller, report); c.Result != authority.OK || d.Result != authority.OK {
		t.Fatalf("confirm %+v, drain report %+v", c, d)
	}
	alive, tn.dumps = false, nil
	if err := tn.WatchEpochs(ctx); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("second epoch: %v, block %s, want Cleaning", err, tn.block(t).State)
	}
	tn.Media = media(9)
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("second epoch: block %s at its first read, want Cleaning", got)
	}
	boot += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" || tn.block(t).CoolingBase != 9 {
		t.Errorf("second epoch: block %s with base %d, want Cooling with 9", got, tn.block(t).CoolingBase)
	}
}

// cooling leaves testBlock in Cooling since boottime 42 with base.
func (tn *testNode) cooling(t *testing.T, base uint64) {
	t.Helper()
	tn.unprepared(t)
	tn.Media = media(base)
	if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != "Cooling" {
		t.Fatalf("Clean: %v, block %s", err, tn.block(t).State)
	}
}

// After 30 s of CLOCK_BOOTTIME without inbound packets, a relaxation
// offers the block again.
func TestCooling30s(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	gen := tn.api.eo.Status.Generation
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{CoolingTime - time.Nanosecond, "Cooling"}, {CoolingTime, "Available"}} {
		tn.Boottime = func() int64 { return 42 + int64(c.after) }
		if err := tn.FinishCooling(context.Background()); err != nil || tn.block(t).State != c.want {
			t.Errorf("after %v: %v, block %s, want %s", c.after, err, tn.block(t).State, c.want)
		}
	}
	if b := tn.block(t); b.Epoch != (ids.EpochID{}) || b.CoolingBase != 0 || b.CoolingTable != 0 || tn.api.eo.Status.Generation <= gen {
		t.Errorf("block %+v at generation %d, want it reset and the record past %d", b, tn.api.eo.Status.Generation, gen)
	}
	tn.noIntent(t, "after Cooling")
	// The read under the external lock, the last before the CAS.
	want := `"kind":"cooling-read","data":{"block":"` + testBlock + `","moved":""}}`
	if got := tn.log.String(); strings.Count(got, `"kind":"cooling-read"`) != 1 || !strings.Contains(got, want) {
		t.Errorf("events %q, want one %s", got, want)
	}
}

// Inbound packets, a counter below the base, a table or counter made
// again with the base's count, or a holder keep the block from Available.
func TestCoolingNotOffered(t *testing.T) {
	for _, c := range []struct {
		name   string
		read   MediaCount
		holder string
		want   string
		reason string
		logged string
	}{
		{"inbound packet", MediaCount{Packets: 6, Handle: 9, Table: 3}, "", "Quarantined", "CoolingInbound", ""},
		{"counter reset", MediaCount{Packets: 4, Handle: 9, Table: 3}, "", "Quarantined", "CounterReset", ""},
		{"counter made again", MediaCount{Packets: 5, Handle: 10, Table: 3}, "", "Quarantined", "CounterReset", `"counter":10,"table":3}`},
		{"table made again", MediaCount{Packets: 5, Handle: 9, Table: 4}, "", "Quarantined", "CounterReset", `"counter":9,"table":4}`},
		{"holder", MediaCount{Packets: 5, Handle: 9, Table: 3}, testUID, "Cooling", "Unprepare", ""},
	} {
		tn := newTestNode(t)
		tn.cooling(t, 5)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.ClaimUID = c.holder
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		tn.Media = func(context.Context, string) (MediaCount, error) { return c.read, nil }
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
		if err := tn.FinishCooling(context.Background()); err != nil || tn.block(t).State != c.want {
			t.Errorf("%s: %v, block %s, want %s", c.name, err, tn.block(t).State, c.want)
		}
		if r := tn.reason(t); r != c.reason {
			t.Errorf("%s: reason %q, want %q", c.name, r, c.reason)
		}
		if got := tn.log.String(); strings.Contains(got, "counter-reset") != (c.logged != "") || !strings.Contains(got, c.logged) {
			t.Errorf("%s: events %q, want a counter-reset with %q only for a new handle", c.name, got, c.logged)
		}
	}
}

// A block that is no longer Cooling, or has a holder, when the offer's CAS
// takes effect stays as it is, though nothing abandoned the offer.
func TestOfferChecksBlockAgain(t *testing.T) {
	for _, c := range []struct{ state, holder string }{{"Quarantined", ""}, {"Prepared", testUID}, {"Cooling", testUID}} {
		tn := newTestNode(t)
		tn.cooling(t, 5)
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
		tn.api.onCAS = func() {
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
					b.State, b.ClaimUID = c.state, c.holder
					return nil
				})
			})
			if err != nil {
				t.Error(err)
			}
		}
		if err := tn.FinishCooling(t.Context()); err == nil || !strings.Contains(err.Error(), "not offered") {
			t.Errorf("%s held by %q: %v, want it not offered", c.state, c.holder, err)
		}
		if b := tn.block(t); b.State != c.state || b.ClaimUID != c.holder || b.CoolingBase != 5 {
			t.Errorf("%s held by %q: block %+v, want it as it was", c.state, c.holder, b)
		}
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("%s held by %q: open intents %+v, want none", c.state, c.holder, open)
		}
	}
}

// A packet that comes after the first read of the counter, before the
// external lock, still keeps the block from Available.
func TestCoolingInboundBeforeLock(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	packets := uint64(5)
	tn.Media = func(context.Context, string) (MediaCount, error) {
		p := packets
		packets = 6
		return MediaCount{Packets: p, Handle: 9, Table: 3}, nil
	}
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	if err := tn.FinishCooling(context.Background()); err != nil || tn.block(t).State != "Quarantined" {
		t.Errorf("%v, block %s, want Quarantined", err, tn.block(t).State)
	}
	if r := tn.reason(t); r != "CoolingInbound" {
		t.Errorf("reason %q, want CoolingInbound", r)
	}
	if want := `"kind":"cooling-read","data":{"block":"` + testBlock + `","moved":"CoolingInbound"}}`; !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
}

// A block that was cooling when the host rebooted cools again from the
// start of the new boot, from a counter base of 0 with the handles of the
// new boot's table, or none while it cannot be read (design L721).
func TestCoolingFromEarlierBoot(t *testing.T) {
	for _, c := range []struct {
		name    string
		first   error  // of the read that restarts Cooling
		handles uint64 // the base's table handle after it
		packets uint64 // read at the end of Cooling
		table   uint64
		want    string
	}{
		{"silent", nil, 5, 0, 5, "Available"},
		{"inbound", nil, 5, 3, 5, "Quarantined"},
		{"table made again", nil, 5, 0, 6, "Quarantined"},
		{"no table at the restart", errors.New("no table"), 0, 0, 6, "Available"},
	} {
		tn := newTestNode(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State, b.StateBootID, b.StateBoottime, b.CoolingBase = "Cooling", "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", 42, 7
				b.CoolingCounter, b.CoolingTable = 9, 3
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		tn.Media = func(context.Context, string) (MediaCount, error) { return MediaCount{Handle: 1, Table: 5}, c.first }
		ctx := context.Background()
		tn.Boottime = func() int64 { return int64(time.Hour) }
		// As in each round of the node, Clean goes first.
		err = errors.Join(tn.Clean(ctx), tn.FinishCooling(ctx))
		if b := tn.block(t); err != nil || b.State != "Cooling" || b.StateBootID != tn.BootID || b.StateBoottime != int64(time.Hour) || b.CoolingBase != 0 || b.CoolingTable != c.handles {
			t.Errorf("%s: first round %v, block %+v; want Cooling since now in this boot from base 0 in table %d", c.name, err, b, c.handles)
		}
		tn.Media = func(context.Context, string) (MediaCount, error) {
			return MediaCount{Packets: c.packets, Handle: 1, Table: c.table}, nil
		}
		tn.Boottime = func() int64 { return int64(time.Hour + CoolingTime) }
		if err := tn.FinishCooling(ctx); err != nil || tn.block(t).State != c.want {
			t.Errorf("%s: after CoolingTime %v, block %s, want %s", c.name, err, tn.block(t).State, c.want)
		}
	}
}

// A cooled block's relaxation whose CAS answer was lost is settled by the
// next round, instead of holding the record.
func TestCoolingAfterLostCAS(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	tn.api.lostCAS = 1
	ctx := context.Background()
	if err := tn.FinishCooling(ctx); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	if err := errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx)); err != nil || tn.block(t).State != "Available" {
		t.Errorf("next round: %v, block %s, want Available", err, tn.block(t).State)
	}
	tn.noIntent(t, "after the next round")
}

// The media counter is read again before a cooled block whose CAS answer
// was lost is offered, in the next round or at a start: a packet since the
// base quarantines it, and a counter that cannot be read leaves it Cooling
// with no intent open, for the round after.
func TestCoolingReadAfterLostCAS(t *testing.T) {
	unread := func(context.Context, string) (MediaCount, error) { return MediaCount{}, errors.New("no table") }
	for _, c := range []struct {
		name  string
		media func(context.Context, string) (MediaCount, error)
		first string // the block's state after it
		why   string // of its last tightening
		want  string // and after the next round, with the counter at its base
	}{
		{"moved", media(500), "Quarantined", "CoolingInbound", "Quarantined"},
		{"reset", media(4), "Quarantined", "CounterReset", "Quarantined"},
		{"unread", unread, "Cooling", "MediaCounterUnread", "Available"},
	} {
		for _, took := range []bool{false, true} {
			for _, restart := range []bool{false, true} {
				tn, _ := startTwo(t)
				tn.cooling(t, 5)
				ctx := t.Context()
				if err := tn.Reconcile.SyncTightenings(ctx); err != nil {
					t.Fatal(err)
				}
				tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
				if took {
					tn.api.lostCAS = 1
				} else {
					tn.api.casErrs = 1
				}
				if err := tn.FinishCooling(ctx); !errors.Is(err, reconcile.ErrUnknown) {
					t.Fatalf("%s: first round: %v, want an unknown CAS outcome", c.name, err)
				}
				tn.Media = c.media
				var err error
				if restart {
					err = tn.reconcileStart(ctx, tn.api.eo.DeepCopy())
				} else {
					err = errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx))
				}
				if got, open := tn.block(t).State, tn.openIntents(t); err != nil || got != c.first || tn.reason(t) != c.why || len(open) != 0 {
					t.Errorf("%s, took %t, restart %t: %v, block %s for %q with intents %+v; want %s for %q with none",
						c.name, took, restart, err, got, tn.reason(t), open, c.first, c.why)
				}
				tn.Media = media(5)
				err = errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx))
				if got := tn.block(t).State; err != nil || got != c.want {
					t.Errorf("%s, took %t, restart %t: next round: %v, block %s, want %s", c.name, took, restart, err, got, c.want)
				}
			}
		}
	}
}

// A relaxation to Available that no CAS confirmed does not end Cooling.
func TestCoolingIntentNotConfirmed(t *testing.T) {
	for _, st := range []reconcile.IntentState{reconcile.Written, reconcile.Sent} {
		tn := newTestNode(t)
		tn.cooling(t, 5)
		in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.CoolingToAvailable, TargetGen: 9, State: st, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
		if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(in) }); err != nil {
			t.Fatal(err)
		}
		if err := tn.FinishCooling(t.Context()); err != nil || tn.block(t).State != "Cooling" {
			t.Errorf("intent %v: FinishCooling: %v, block %s, want Cooling", st, err, tn.block(t).State)
		}
	}
}

// After a relay the block goes through Cleaning and Cooling back to
// Available without its epoch, so that the next claim's Unprepare moves
// it to Cleaning again. The relay's claim stays authorized.
func TestBlockReusedAfterRelay(t *testing.T) {
	tn := newTestNode(t)
	alive := false
	tn.started(t, &alive)
	ctx := context.Background()
	if err := errors.Join(tn.WatchEpochs(ctx), tn.unprepare(t, testUID)); err != nil {
		t.Fatal(err)
	}
	tn.dumps = nil
	if err := tn.Clean(ctx); err != nil || tn.block(t).State != "Cooling" {
		t.Fatalf("Clean: %v, block %s", err, tn.block(t).State)
	}
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	if err := tn.FinishCooling(ctx); err != nil || tn.block(t).State != "Available" {
		t.Fatalf("FinishCooling: %v, block %s", err, tn.block(t).State)
	}
	if r := tn.authorize(t); r.Result != authority.AlreadyAuthorized {
		t.Errorf("the relay's claim again: reply %+v, want %s", r, authority.AlreadyAuthorized)
	}
	const next = "7c1e2d4c-5b6a-4978-8c9d-0e1f2a3b4c5e"
	if _, err := tn.prepareClaim(t, testClaim(next)); err != nil {
		t.Fatal(err)
	}
	if err := tn.unprepare(t, next); err != nil || tn.block(t).State != "Cleaning" {
		t.Errorf("Unprepare of the next claim: %v, block %s, want Cleaning", err, tn.block(t).State)
	}
}

// A claim with an allocation of a block that another claim holds gets the
// block only once it is Available again. Until then each state is published
// as a taint and refuses the claim, which changes nothing.
func TestReuseWithStaleAllocation(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.Media = media(5)
	ctx, next := t.Context(), testClaim(otherUID)
	cooled := func(after time.Duration) func() error {
		return func() error {
			tn.Boottime = func() int64 { return 42 + int64(after) }
			return tn.FinishCooling(ctx)
		}
	}
	for _, c := range []struct {
		step        func() error
		state, code string
	}{
		{func() error { return nil }, "Prepared", BlockHeld},
		{func() error { return tn.unprepare(t, testUID) }, "Cleaning", BlockNotAvailable},
		{func() error { return tn.Clean(ctx) }, "Cooling", BlockNotAvailable},
		{cooled(CoolingTime - time.Nanosecond), "Cooling", BlockNotAvailable},
	} {
		if err := c.step(); err != nil {
			t.Fatalf("to %s: %v", c.state, err)
		}
		b, gen := tn.block(t), tn.api.eo.Status.Generation
		if d := tn.publishedDevices(t)[0]; b.State != c.state || len(d.Taints) != 1 || d.Taints[0].Value != c.state {
			t.Errorf("block %s published with taints %v, want %s", b.State, d.Taints, c.state)
		}
		_, err := tn.prepareClaim(t, next)
		if err == nil || !strings.Contains(err.Error(), c.code) || errors.Is(err, reconcile.ErrRetry) != (c.code == BlockHeld) {
			t.Errorf("%s: Prepare = %v, want %s", c.state, err, c.code)
		}
		if after := tn.block(t); !reflect.DeepEqual(after, b) || tn.api.eo.Status.Generation != gen {
			t.Errorf("%s: block %+v after the refusal, want %+v", c.state, after, b)
		}
	}
	if err := cooled(CoolingTime)(); err != nil {
		t.Fatal(err)
	}
	if d := tn.publishedDevices(t)[0]; len(d.Taints) != 0 {
		t.Errorf("published with taints %v after CoolingTime, want none", d.Taints)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare of the earlier claim = %v, want %s", err, ClaimRevoked)
	}
	if _, err := tn.prepareClaim(t, next); err != nil || tn.block(t).ClaimUID != otherUID {
		t.Errorf("Prepare = %v, block held by %q, want %s", err, tn.block(t).ClaimUID, otherUID)
	}
}

// reason returns the reason of the last tightening, not synced in a test.
func (tn *testNode) reason(t *testing.T) string {
	t.Helper()
	var c state.Change
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		g, err := tx.Gen(testRecord)
		if err != nil {
			return err
		}
		c, _, err = tx.Sync(testRecord, g.LocalGen)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return c.Reason
}

// A live socket in a Cleaning block's range is conflicting evidence,
// also in a scan that is not complete, except one on the gateIngress of a
// block never authorized (design L773).
func TestCleaningSocketConflict(t *testing.T) {
	for _, c := range []struct {
		name       string
		authorized bool
		addr       string
		complete   bool
		want       string
	}{
		{"never authorized, media", false, "10.77.0.11:20000", true, "Quarantined"},
		{"never authorized, media, incomplete", false, "10.77.0.11:20000", false, "Quarantined"},
		{"never authorized, gateIngress", false, "10.77.0.11:25001", true, "Cleaning"},
		{"relay ended, gateIngress", true, "10.77.0.11:25001", true, "Quarantined"},
		{"never authorized, relayBackend", false, "127.0.0.1:26001", true, "Quarantined"},
	} {
		tn := newTestNode(t)
		if c.authorized {
			alive := false
			tn.started(t, &alive)
			if err := tn.WatchEpochs(context.Background()); err != nil {
				t.Fatal(err)
			}
		} else {
			tn.unprepared(t)
		}
		d := gateDump(c.addr, 9)
		d.Complete = c.complete
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: d}
		if c.addr == "127.0.0.1:26001" {
			d.Sockets[0].Proto = sockdiag.TCP
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: d}
		}
		if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != c.want {
			t.Errorf("%s: %v, block %s, want %s", c.name, err, tn.block(t).State, c.want)
		}
		if r := tn.reason(t); c.want == "Quarantined" && r != "CleaningEvidenceConflict" {
			t.Errorf("%s: reason %q, want CleaningEvidenceConflict", c.name, r)
		}
	}
}
