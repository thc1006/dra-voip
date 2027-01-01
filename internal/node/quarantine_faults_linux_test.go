//go:build dravoip_faults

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
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// A quarantine and a round that isolates kill the relay also when the
// commit's outcome is unknown and the ledger's Stop ends the context.
func TestKillsRelayOutcomeUnknown(t *testing.T) {
	for _, row := range []int{0, 7, 10} { // 0 is a quarantine
		var tn *testNode
		var relay *exec.Cmd
		if row == 0 {
			tn, relay = startedRelay(t)
		} else {
			tn, relay = isolating(t, row)
		}
		ctx, cancel := context.WithCancel(t.Context())
		tn.Ledger.Stop = func(error) { cancel() }
		faultsIn(t)(fault.StoreCommitErrorAfter, 1)
		var err error
		if row == 0 {
			err = tn.quarantine(ctx, testBlock, "Starting", "ForeignSocket")
		} else {
			err = tn.reconcileRound(ctx)
		}
		if ce, ok := errors.AsType[*state.CommitError](err); !ok || !ce.Unknown || ctx.Err() == nil {
			t.Errorf("row %d: %v, want a commit of unknown outcome and the context ended", row, err)
		}
		cancel()
		err = waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
			t.Errorf("row %d: relay ended with %v, want SIGKILL", row, err)
		}
	}
}

// The journals of a block's earlier claims are set aside before the commit
// of the transaction that finds the block not quarantined, and so before
// any quarantine that waits for it.
func TestCollectJournalsBeforeCommit(t *testing.T) {
	tn, dir := grantedAgain(t)
	faultsIn(t)(fault.StoreCommitErrorBefore, 1)
	if err := tn.CollectEpochs(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("CollectEpochs: %v, want ErrRetry", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%v, want the journal gone before the commit", err)
	}
}

// A second, different drain report kills the relay whatever its commit
// returns, and the block goes to Quarantined, not to Cleaning.
func TestDrainReportConflictWhateverCommit(t *testing.T) {
	for _, point := range []string{"frozen", fault.StoreCommitErrorBefore, fault.StoreCommitErrorAfter} {
		tn, relay, epoch, report := drainReported(t)
		pid := relay.Process.Pid
		tn.Ledger.Stop = func(error) {}
		if point == "frozen" {
			tn.Ledger.frozen = time.Now().Add(time.Hour)
		} else {
			faultsIn(t)(point, 1)
		}
		report.Seq++
		if r := tn.reportDrainComplete(pid, epoch, report); r.Result != authority.Unavailable {
			t.Errorf("%s: second report: %+v, want %s", point, r, authority.Unavailable)
		}
		err := waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
			t.Errorf("%s: relay ended with %v, want SIGKILL", point, err)
		}
		tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
		tn.Ledger.frozen = time.Time{}
		// After an unknown outcome only the next start records the end.
		if err := tn.WatchEpochs(t.Context()); err != nil && point != fault.StoreCommitErrorAfter {
			t.Errorf("%s: %v", point, err)
		}
		if b, e := tn.block(t), tn.epochOf(t, epoch); b.State != "Quarantined" || e.DrainConflict.Seq != report.Seq {
			t.Errorf("%s: block %s, conflict %+v; want Quarantined, the second report", point, b.State, e.DrainConflict)
		}
		if len(tn.conflicts) != 0 && point != fault.StoreCommitErrorAfter {
			t.Errorf("%s: %d reports kept after the end, want none", point, len(tn.conflicts))
		}
	}
}
