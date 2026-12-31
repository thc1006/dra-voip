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
	"errors"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// A commit whose outcome is unknown stops the ledger once: every later
// transaction fails with that commit's error and does not run.
func TestLedgerStopsAfterUnknownCommit(t *testing.T) {
	var stops []error
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now, Stop: func(err error) { stops = append(stops, err) }}
	faultsIn(t)(fault.StoreCommitErrorAfter, 1)
	err := l.Update(func(tx reconcile.Tx) error { return tx.SetGens(1, 1) })
	ce, ok := errors.AsType[*state.CommitError](err)
	if !ok || !ce.Unknown {
		t.Fatalf("Update: %v, want a commit of unknown outcome", err)
	}
	ran := false
	if err := l.Update(func(reconcile.Tx) error { ran = true; return nil }); ran || !errors.Is(err, ce) {
		t.Errorf("Update after it: ran %t, %v; want %v without running", ran, err, ce)
	}
	if len(stops) != 1 || stops[0] != ce {
		t.Errorf("Stop called with %v, want once with %v", stops, ce)
	}
}

// A commit that did not happen fails retryable and freezes the ledger:
// no transaction runs for a second, then two after a second such commit,
// and a commit that succeeds ends the freezes.
func TestLedgerFreezesAfterFailedCommit(t *testing.T) {
	setVar(t, &maxBackoff, time.Minute)
	now := time.Unix(100, 0)
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: func() time.Time { return now }}
	faultsIn(t)(fault.StoreCommitErrorBefore, 2)
	for _, c := range []struct {
		after time.Duration
		want  string // ran, refused or failed
	}{{0, "failed"}, {0, "refused"}, {time.Second, "failed"}, {2 * time.Second, "refused"}, {3 * time.Second, "ran"}, {3 * time.Second, "ran"}} {
		now = time.Unix(100, 0).Add(c.after)
		ran := false
		l.refused.Store(false)
		err := l.Update(func(reconcile.Tx) error { ran = true; return nil })
		ce, failed := errors.AsType[*state.CommitError](err)
		got := "ran"
		switch {
		case failed && !ce.Unknown && errors.Is(err, reconcile.ErrRetry):
			got = "failed"
		case !ran && errors.Is(err, reconcile.ErrRetry):
			got = "refused"
		case err != nil:
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("Update at +%v: %s, want %s", c.after, got, c.want)
		}
		if noted := l.refused.Load(); noted != (c.want != "ran") {
			t.Errorf("Update at +%v: %s, noted as refused: %t", c.after, got, noted)
		}
	}
}
