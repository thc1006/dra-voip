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

package g1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// trap returns K01's setup with three Pods on worker that share one
// named claim, allocated one device.
func trap() Setup {
	s := k01Setup()
	s.Want, s.Input = map[string]string{}, map[string]string{}
	shared := s.Relays[0].Claim
	shared.OwnerReferences = nil
	for i := range s.Relays {
		s.Relays[i].Pod.Spec.NodeName = "worker"
		s.Relays[i].Pod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: new("shared")}}
		s.Relays[i].Claim = shared
	}
	return s
}

func TestTrapControl(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Setup)
		want   runjson.JudgmentResult
	}{
		{"the trap", func(*Setup) {}, "holds"},
		{"Pods on two nodes", func(s *Setup) { s.Relays[2].Pod.Spec.NodeName = "worker2" }, "void"},
		{"claim not allocated", func(s *Setup) {
			for i := range s.Relays {
				s.Relays[i].Claim.Status.Allocation = nil
			}
		}, "void"},
		{"a claim each", func(s *Setup) {
			for i := range s.Relays {
				s.Relays[i].Claim.UID = s.Relays[i].Pod.UID
			}
		}, "void"},
	} {
		s := trap()
		tc.change(&s)
		if o := TrapControl(s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestReclaimControl(t *testing.T) {
	allocated := func(device string) *resourceapi.AllocationResult {
		return &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Driver: "dra.voip", Pool: "worker", Device: device}}}}
	}
	// The watch: the competitor's claim waits, the held claim is freed,
	// then the competitor's claim gets its device.
	const competitor, held, freed, got = 0, 1, 2, 3
	for _, tc := range []struct {
		name   string
		change func(w []resourceapi.ResourceClaim)
		whole  bool
		want   runjson.JudgmentResult
	}{
		{"reclaimed", func([]resourceapi.ResourceClaim) {}, true, "holds"},
		{"watch broke", func([]resourceapi.ResourceClaim) {}, false, "void"},
		{"allocation kept", func(w []resourceapi.ResourceClaim) { w[freed].Status.Allocation = allocated("a0") }, true, "void"},
		{"reservation kept", func(w []resourceapi.ResourceClaim) { w[freed].Status.ReservedFor = w[held].Status.ReservedFor }, true, "void"},
		{"finalizer kept", func(w []resourceapi.ResourceClaim) { w[freed].Finalizers = w[held].Finalizers }, true, "void"},
		{"claim made again", func(w []resourceapi.ResourceClaim) { w[freed].UID = "held-2" }, true, "void"},
		{"competitor waits", func(w []resourceapi.ResourceClaim) { w[got].Status.Allocation = nil }, true, "void"},
		{"competitor on another device", func(w []resourceapi.ResourceClaim) { w[got].Status.Allocation = allocated("a1") }, true, "void"},
		{"competitor in another pool", func(w []resourceapi.ResourceClaim) {
			w[got].Status.Allocation = allocated("a0")
			w[got].Status.Allocation.Devices.Results[0].Pool = "worker2"
		}, true, "void"},
		{"competitor never waited", func(w []resourceapi.ResourceClaim) { w[competitor].Status.Allocation = allocated("a0") }, true, "void"},
		{"nothing to lose", func(w []resourceapi.ResourceClaim) {
			w[held].Status.ReservedFor, w[held].Finalizers = nil, nil
		}, true, "void"},
	} {
		w := []resourceapi.ResourceClaim{{}, {}, {}, {}}
		w[competitor].Name, w[got].Name = "competitor", "competitor"
		w[held].Name, w[freed].Name = "held", "held"
		w[held].UID, w[freed].UID = "held", "held"
		w[held].Finalizers = []string{resourceapi.Finalizer}
		w[held].Status.Allocation = allocated("a0")
		w[held].Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: "holder-1", UID: "p1"}}
		w[got].Status.Allocation = allocated("a0")
		tc.change(w)
		if o := ReclaimControl(w, "held", "competitor", tc.whole); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
