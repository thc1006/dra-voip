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
