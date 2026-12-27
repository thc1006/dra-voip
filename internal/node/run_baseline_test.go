//go:build linux && dravoip_baseline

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
	"net/http"
	"os"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The baseline build starts no kubelet plugin and publishes nothing; its
// /readyz turns 200 once a round concluded, with a record of the node's
// own or without one.
func TestBaselineRunReadyWhenStarted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record bool
	}{{name: "no record"}, {name: "record", record: true}} {
		t.Run(tc.name, func(t *testing.T) {
			tn := newTestNode(t)
			if tc.record {
				tn.api.eo = testEO()
				tn.api.put(v1alpha1.EndpointOwnershipStatus{})
			}
			r := startRun(t, tn)
			r.waitReadyz(t, http.StatusOK, publishWait)
			if ents, err := os.ReadDir(r.registrar); err != nil || len(ents) > 0 {
				t.Errorf("registrar directory %v, %v; want empty", ents, err)
			}
			list, err := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{})
			if err != nil || len(list.Items) > 0 {
				t.Errorf("ResourceSlices %+v, %v; want none", list, err)
			}
		})
	}
}

// notRefused returns eo as another machine's record, which the node cannot
// refuse, as its block does not parse.
func notRefused(eo *v1alpha1.EndpointOwnership) *v1alpha1.EndpointOwnership {
	moved := eo.DeepCopy()
	moved.Spec.Owners = append(moved.Spec.Owners, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2})
	moved.Spec.Blocks[0].Name = "ep-000000000000000000000000"
	return moved
}

// The baseline build's /readyz answers 503 until a round concludes. The
// errors of the last two cases would stop Run in the first round, so the
// first list after the restart fails in each case.
func TestBaselineRunNotReadyBeforeRound(t *testing.T) {
	for _, tc := range []struct {
		name     string
		listErrs int
		change   func(tn *testNode)
	}{
		{"list fails", 1 << 30, func(*testNode) {}},
		// The first start of a boot writes its bootNonce to the record.
		{"own record not written", 1, func(tn *testNode) {
			tn.BootID, tn.api.statusErrs = otherUID, 1<<30
		}},
		{"other record not refused", 1, func(tn *testNode) {
			tn.api.others = []*v1alpha1.EndpointOwnership{notRefused(&tn.api.eo)}
			tn.api.eo = testEO()
			tn.api.eo.Name = "lab.10.77.0.12"
			tn.api.put(v1alpha1.EndpointOwnershipStatus{})
		}},
		{"two records", 1, func(tn *testNode) {
			second := testEO()
			second.Name = "lab.10.77.0.12"
			tn.api.others = []*v1alpha1.EndpointOwnership{&second}
		}},
		{"other record not refused, none of its own", 1, func(tn *testNode) {
			tn.api.others = []*v1alpha1.EndpointOwnership{notRefused(&tn.api.eo)}
			tn.api.eo = v1alpha1.EndpointOwnership{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn := newTestNode(t)
			tn.api.eo = testEO()
			tn.api.put(v1alpha1.EndpointOwnershipStatus{})
			dir := t.TempDir()
			r := startRunIn(t, tn, dir)
			r.waitReadyz(t, http.StatusOK, publishWait)
			if err := r.stop(); err != nil {
				t.Fatal(err)
			}
			tn.api.mu.Lock()
			tn.api.lists, tn.api.listErrs = 0, tc.listErrs
			tc.change(tn)
			tn.api.mu.Unlock()
			r = startRunIn(t, tn, dir)
			// The third list starts after the second round ended.
			for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
				tn.api.mu.Lock()
				lists := tn.api.lists
				tn.api.mu.Unlock()
				if lists >= 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d lists after %s, want 3", lists, publishWait)
				}
			}
			if got := readyz(r.readyz); got != http.StatusServiceUnavailable {
				t.Fatalf("/readyz %d after a failed round, want 503", got)
			}
			tn.api.mu.Lock()
			tn.api.listErrs, tn.api.statusErrs, tn.api.others = 0, 0, nil
			tn.api.mu.Unlock()
			r.waitReadyz(t, http.StatusOK, publishWait)
		})
	}
}
