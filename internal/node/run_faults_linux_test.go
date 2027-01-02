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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// start/register-early makes the node register before it rebuilds the
// files of a held claim, the order D11-G1 must catch.
func TestRunRegisterEarly(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID))); err != nil {
		t.Fatal(err)
	}
	setVar(t, &fault.Dir, t.TempDir())
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+fault.StartRegisterEarly+`","action":"reorder","count":1}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	tn.log.Reset()
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	log := tn.log.String()
	register, rename := strings.Index(log, `"kind":"register"`), strings.Index(log, `"kind":"rename"`)
	if register < 0 || rename < 0 || register > rename {
		t.Errorf("events %q: want register, then the rebuild's rename", log)
	}
	if b, _ := os.ReadFile(filepath.Join(fault.Dir, "fault-hits.log")); !strings.Contains(string(b), fault.StartRegisterEarly) {
		t.Errorf("fault-hits.log %q does not name %s", b, fault.StartRegisterEarly)
	}
}

// A commit that did not happen, at store/commit-error-before, fails its
// call but does not end the node or Quarantine a block: a Prepare fails,
// retryable, while commits fail, and succeeds once they do not and the
// freeze after the last failure is over.
func TestRunCommitErrorBefore(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	fail := faultsIn(t)
	r := startRun(t, tn)
	r.devices(t, 1)
	fail(fault.StoreCommitErrorBefore, 1000)
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("Prepare while commits fail: %v, want a retryable error", err)
	}
	if b, _ := os.ReadFile(filepath.Join(fault.Dir, "fault-hits.log")); !strings.Contains(string(b), fault.StoreCommitErrorBefore) {
		t.Fatalf("fault-hits.log %q does not name %s", b, fault.StoreCommitErrorBefore)
	}
	if err := os.Remove(filepath.Join(fault.Dir, "faults.json")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, err := tn.prepare(t)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Prepare 5 s after commits succeed again: %v", err)
		}
	}
	select {
	case err := <-r.done:
		r.done <- nil
		t.Fatalf("Run ended: %v", err)
	default:
	}
	// The rounds publish the prepared block with its state.
	if got := r.waitTaint(t, "Prepared"); got != "Prepared" {
		t.Errorf("published state %s, want Prepared", got)
	}
	tn.bqs.mu.Lock()
	defer tn.bqs.mu.Unlock()
	if len(tn.bqs.objs) != 0 {
		t.Errorf("%d BlockQuarantines, want none", len(tn.bqs.objs))
	}
}

// A commit of unknown outcome, at store/commit-error-after, ends Run with
// its error once the marker names this boot and the commit. The next
// start settles it as happened: it serves the block without a taint and
// removes the marker.
func TestRunCommitErrorAfter(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	fail := faultsIn(t)
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	fail(fault.StoreCommitErrorAfter, 1)
	var ce *state.CommitError
	select {
	case err := <-r.done:
		r.done <- nil
		var ok bool
		if ce, ok = errors.AsType[*state.CommitError](err); !ok || !ce.Unknown {
			t.Fatalf("Run = %v, want a commit of unknown outcome", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
	}
	marker := filepath.Join(dir, "run", "commit-error")
	b, err := os.ReadFile(marker)
	if f := strings.Fields(string(b)); err != nil || len(f) != 4 || f[1] != testUID || f[3] != fmt.Sprint(ce.TxID) {
		t.Errorf("marker %q, %v; want this boot's, of transaction %d", b, err, ce.TxID)
	}
	if newest := newestTx(t, dir); newest != ce.TxID {
		t.Fatalf("newest transaction on the disk %d, want the failed commit's %d", newest, ce.TxID)
	}
	r = startRunIn(t, tn, dir)
	if d := r.devices(t, 1); len(d[0].Taints) != 0 {
		t.Errorf("device %+v after the restart, want no taint", d[0])
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("marker after the restart: %v, want it removed", err)
	}
	tn.bqs.mu.Lock()
	defer tn.bqs.mu.Unlock()
	if len(tn.bqs.objs) != 0 {
		t.Errorf("%d BlockQuarantines, want none", len(tn.bqs.objs))
	}
}

// A failed commit of a new state.db, the first one or the corruption
// path's, ends the start with its error, and one of unknown outcome
// leaves the marker of its transaction before it releases the lock. The
// next start serves the block, once it finished the corruption path, and
// removes the marker.
func TestRunNewDBCommitError(t *testing.T) {
	for _, c := range []struct {
		point   string
		unknown bool
	}{{fault.StoreCommitErrorBefore, false}, {fault.StoreCommitErrorAfter, true}} {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s archive %t", c.point, archive), func(t *testing.T) {
				fail := faultsIn(t)
				var tn *testNode
				var dir string
				if archive {
					tn, dir = servedThenCorrupt(t)
				} else {
					tn, dir = newTestNode(t), t.TempDir()
					tn.api.eo = testEO()
					tn.api.put(v1alpha1.EndpointOwnershipStatus{})
				}
				marker := filepath.Join(dir, "run", "commit-error")
				var b []byte
				var noted error
				setVar(t, &closeLock, func(l *state.Lock) error {
					b, noted = os.ReadFile(marker)
					return l.Close()
				})
				fail(c.point, 1)
				r := startRunIn(t, tn, dir)
				err := <-r.done
				r.done <- nil
				ce, ok := errors.AsType[*state.CommitError](err)
				if !ok || ce.Unknown != c.unknown {
					t.Fatalf("Run = %v, want a commit error with unknown %t", err, c.unknown)
				}
				if f := strings.Fields(string(b)); c.unknown && (len(f) != 4 || f[3] != fmt.Sprint(ce.TxID)) || !c.unknown && !errors.Is(noted, fs.ErrNotExist) {
					t.Errorf("marker at the release of the lock %q, %v; want one of transaction %d: %t", b, noted, ce.TxID, c.unknown)
				}
				r = startRunIn(t, tn, dir)
				if archive {
					r.archivedRow9(t, dir)
				} else {
					r.devices(t, 1)
				}
				if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("marker after the next start: %v, want it removed", err)
				}
			})
		}
	}
}
