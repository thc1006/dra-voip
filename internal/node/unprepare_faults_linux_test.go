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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// Each step of an Unprepare that fails keeps the holder, and the claim's
// revocation, until kubelet calls again (design L300).
func TestUnprepareFailureKeepsHolder(t *testing.T) {
	for _, point := range []string{fault.UnprepareAfterRevoke, fault.UnprepareAfterCDIDelete, fault.UnprepareAfterConfigDelete} {
		tn := newTestNode(t)
		tn.prepared(t)
		old := fault.Dir
		setVar(t, &fault.Dir, t.TempDir())
		err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		err = tn.unprepare(t, testUID)
		fault.Dir = old
		if err == nil {
			t.Fatalf("%s: no error", point)
		}
		_, revoked := tn.revocation(t, testUID)
		if b := tn.block(t); b.ClaimUID != testUID || !revoked {
			t.Errorf("%s: holder %q, revoked %v; want the holder kept and the revocation", point, b.ClaimUID, revoked)
		}
		if err := tn.unprepare(t, testUID); err != nil || tn.block(t).ClaimUID != "" {
			t.Errorf("%s: retry %v, holder %q", point, err, tn.block(t).ClaimUID)
		}
	}
}

// The revocation abandons an open AuthorizeStart intent too (design
// L267): an Unprepare that stops after it, during the CAS, keeps the
// block from starting.
func TestUnprepareAbandonsAuthorizeIntent(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	setVar(t, &fault.Dir, t.TempDir())
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+fault.UnprepareAfterRevoke+`","action":"error","count":1,"errno":5}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if err := tn.unprepare(t, testUID); err == nil {
			t.Error("Unprepare did not stop after the revocation")
		}
	}
	if r := tn.authorize(t); r.Result == authority.OK {
		t.Errorf("reply %+v, want a refusal", r)
	}
	if b := tn.block(t); b.State != "Prepared" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s with epoch %v, want Prepared with none", b.State, b.Epoch)
	}
}

// failOnce makes fault point fail once in the rest of the test.
func failOnce(t *testing.T, point string) {
	t.Helper()
	setVar(t, &fault.Dir, t.TempDir())
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// An Unprepare that fails after its revocation publishes the block's taint
// too.
func TestFailedUnpreparePublishesTaint(t *testing.T) {
	tn, _, other, taints := publishTwo(t)
	tn.mustPrepare(t)
	failOnce(t, fault.UnprepareAfterRevoke)
	if err := tn.unprepare(t, testUID); err == nil {
		t.Fatal("Unprepare did not fail")
	}
	if want := (taintsPlugin{testBlock: "Prepared", other: "Cooling"}); !maps.Equal(taints, want) {
		t.Errorf("published taints %v, want %v", taints, want)
	}
}

// After an Unprepare that failed past its revocation, restarted or not,
// the claim's first confirm is refused and one already written gets OK
// again (design L300).
func TestFirstConfirmRefusedAfterUnprepareFailure(t *testing.T) {
	for _, point := range []string{fault.UnprepareAfterRevoke, fault.UnprepareAfterCDIDelete, fault.UnprepareAfterConfigDelete} {
		for _, restart := range []bool{false, true} {
			for _, confirmed := range []bool{false, true} {
				tn := newTestNode(t)
				alive := true
				epoch := tn.started(t, &alive)
				if confirmed && tn.confirm(os.Getpid(), epoch).Result != authority.OK {
					t.Fatalf("%s: the confirm before Unprepare was refused", point)
				}
				failOnce(t, point)
				if err := tn.unprepare(t, testUID); err == nil {
					t.Fatalf("%s: Unprepare did not fail", point)
				}
				if restart {
					tn.stopServingAll()
					tn.relays = nil
					if err := errors.Join(tn.rebuild(t.Context()), tn.rewatch(t.Context())); err != nil {
						t.Fatal(err)
					}
				}
				want, st := authority.Revoked, "Starting"
				if confirmed {
					want, st = authority.OK, "Serving"
				}
				r := tn.confirm(os.Getpid(), epoch)
				if b := tn.block(t); r.Result != want || b.State != st || b.ClaimUID != testUID {
					t.Errorf("%s, restart %v, confirmed %v: reply %+v, block %s held by %q; want %s, %s held by the claim",
						point, restart, confirmed, r, b.State, b.ClaimUID, want, st)
				}
			}
		}
	}
}

// An Unprepare that revokes the claim after the confirm read its epoch,
// and then fails, keeps the holder: the confirm's transaction finds the
// revocation (design L300).
func TestConfirmRechecksRevocation(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	failOnce(t, fault.UnprepareAfterRevoke)
	first := true
	tn.Alive = func(proc.Identity) (bool, error) {
		if first {
			first = false
			if err := tn.unprepare(t, testUID); err == nil {
				t.Error("Unprepare did not fail")
			}
		}
		return true, nil
	}
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.Revoked {
		t.Errorf("reply %+v, want %s", r, authority.Revoked)
	}
	if b := tn.block(t); b.State != "Starting" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q, want Starting held by the claim", b.State, b.ClaimUID)
	}
}

// A clear of a grant whose files are written, but which was not committed,
// is answered Cleared only once its files are gone.
func TestClearOpenGrantAgain(t *testing.T) {
	tn := newTestNode(t)
	fail := faultsIn(t)
	fail(fault.PrepareBeforeCommit, 1)
	if _, err := tn.prepare(t); err == nil {
		t.Fatal("Prepare passed a failed commit")
	}
	tn.writeCheckpoint(t)
	name := tn.hrs.ask("worker-a", testUID)
	fail(fault.UnprepareAfterRevoke, 2)
	for i := range 2 {
		if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err == nil {
			t.Errorf("round %d: no error from the clear that stopped after the revocation", i)
		}
	}
	if err := tn.AnswerHolderReleases(t.Context(), fake.NewClientset()); err != nil || tn.hrs.status(name).Result != "Cleared" {
		t.Errorf("next round: %v, status %+v, want Cleared", err, tn.hrs.status(name))
	}
	for _, path := range []string{filepath.Join(tn.CDI, files.CDIFileName(testUID)), filepath.Join(tn.Claims, testUID)} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after Cleared: %v, want it gone", path, err)
		}
	}
}
