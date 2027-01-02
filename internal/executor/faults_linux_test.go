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

package executor

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The fault points of this build stay quiet: no faults.json is there.
func init() { fault.Dir = "/nonexistent/dravoip-executor-test" }

// failOnce makes the next hit of point fail with EIO.
func failOnce(t *testing.T, point string) {
	t.Helper()
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// An apply that stops before its first write leaves its intent pending and
// Kamailio as it was; the next one applies the set.
func TestApplyStopsBeforeWrite(t *testing.T) {
	e, ctl, api := applier(t)
	failOnce(t, fault.ExecutorApplyBeforeWrite)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Apply: %v, want EIO", err)
	}
	r, err := e.Load()
	if a := r.Sets[7]; err != nil || !a.Pending || len(ctl.writes()) != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("record of set 7 %+v, %v, writes %q, status %+v; want a pending intent alone", a, err, ctl.writes(), api.set.Status)
	}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 4, "Matched")
}

// An apply that stops after Kamailio holds the set acknowledges it the
// next time without writing it again.
func TestApplyStopsBeforeAck(t *testing.T) {
	e, ctl, api := applier(t)
	failOnce(t, fault.ExecutorApplyBeforeAck)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Apply: %v, want EIO", err)
	}
	r, err := e.Load()
	if a := r.Sets[7]; err != nil || a.Pending || ctl.tables["cand"]["7"] != "4:0:claim-1:"+epoch || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("record of set 7 %+v, %v, cand 7 %q, status %+v; want the set applied, no status", a, err, ctl.tables["cand"]["7"], api.set.Status)
	}
	writes := len(ctl.writes())
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 4, "Matched")
	if w := ctl.writes(); len(w) != writes {
		t.Errorf("writes %q, want none after the first apply's %d", w, writes)
	}
}

// A fence whose fenceAck was not written keeps its term in the record and
// writes the fenceAck the next time, as after a lost reply.
func TestFenceStopsBeforeAck(t *testing.T) {
	e, _, api, acks := fencer(t)
	api.term.Spec.Term = 4
	failOnce(t, fault.ExecutorFenceBeforeAck)
	if err := e.Fence(t.Context()); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Fence: %v, want EIO", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || acks.acks != 0 {
		t.Errorf("record %+v, %v after %d fenceAcks; want term 4 and none", r, err, acks.acks)
	}
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 once", a, acks.acks)
	}
}

// A fenceAck whose reply was lost stands: the next fence records it and
// does not write it again.
func TestFenceStopsAfterAck(t *testing.T) {
	e, _, api, acks := fencer(t)
	api.term.Spec.Term = 4
	failOnce(t, fault.ExecutorFenceAfterAck)
	if err := e.Fence(t.Context()); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Fence: %v, want EIO", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || r.Acked || api.term.Status.FenceAck.Term != 4 {
		t.Errorf("record %+v, %v, fenceAck %+v; want term 4 in both, not recorded as acknowledged", r, err, api.term.Status.FenceAck)
	}
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || !r.Acked || acks.acks != 1 {
		t.Errorf("record %+v, %v after %d fenceAcks; want one, recorded", r, err, acks.acks)
	}
}
