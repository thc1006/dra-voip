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

// added returns an *-add branch that holds: worker gets a1 beside a0,
// relay-3 runs there with a1, and relay-1 and relay-2 keep theirs.
func added() Added {
	a := Added{Node: "worker",
		SlicesBefore: []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0"), slice("worker2", "pool-b", "b0")},
		SlicesAfter:  []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0", "a1"), slice("worker2", "pool-b", "b0")},
		Before:       []Relay{running("relay-1", "pool-a", "a0"), running("relay-2", "pool-b", "b0")},
		Endpoints:    [2]map[string]string{{"relay-1": "1", "relay-2": "2"}, {"relay-1": "1", "relay-2": "2"}},
		Waiter:       running("relay-3", "pool-a", "a1"),
		Record:       record("block-state", `{"block":"a1","from":"","to":"Available"}`)}
	a.After = append([]Relay(nil), a.Before...)
	a.Waiter.Pod.Spec.NodeName = "worker"
	a.Waiter.Pod.Status.Phase = corev1.PodRunning
	a.Waiter.Pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return a
}

func TestAdd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Added)
		want   runjson.JudgmentResult
	}{
		{"one block added", func(*Added) {}, "holds"},
		{"no new device", func(a *Added) { a.SlicesAfter[0] = slice("worker", "pool-a", "a0") }, "fail"},
		{"a device renamed", func(a *Added) { a.SlicesAfter[0] = slice("worker", "pool-a", "a2", "a1") }, "fail"},
		{"new device tainted", func(a *Added) {
			a.SlicesAfter[0].Spec.Devices[1].Taints = []resourceapi.DeviceTaint{{Key: "k", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		}, "fail"},
		{"never Available", func(a *Added) { a.Record = record("register", `{}`) }, "fail"},
		{"relay-3 on the old device", func(a *Added) { a.Waiter = running("relay-3", "pool-a", "a0") }, "fail"},
		{"relay-3 not Ready", func(a *Added) { a.Waiter.Pod.Status.Conditions = nil }, "fail"},
		{"relay-1 moved", func(a *Added) { a.After[0] = running("relay-1", "pool-a", "a1") }, "fail"},
		{"relay-2 rewritten", func(a *Added) { a.Endpoints[1]["relay-2"] = "9" }, "fail"},
		{"running relays not measured", func(a *Added) { a.Before, a.After, a.Endpoints = nil, nil, [2]map[string]string{} }, "void"},
		{"relay-2's endpoint.json not hashed after", func(a *Added) { delete(a.Endpoints[1], "relay-2") }, "void"},
		{"slices before not measured", func(a *Added) { a.SlicesBefore = nil }, "void"},
		{"no event record", func(a *Added) { a.Record = nil }, "void"},
	} {
		a := added()
		tc.change(&a)
		if o := Add(a); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
