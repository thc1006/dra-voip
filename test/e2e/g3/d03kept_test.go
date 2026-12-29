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

package g3

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// killedRelay is relay-2 on worker-b with its container ended by SIGKILL.
func killedRelay() corev1.Pod {
	p := pod("relay-2", "40", "worker-b", true)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137}}}}
	return p
}

// kept is a run in which dra-voip-node crashed twice on worker-a and the
// relay on worker-b was killed, and both blocks went to Quarantined.
func kept() []Kept {
	states := func() []resourceapi.ResourceSlice {
		return []resourceapi.ResourceSlice{slice("10", ""), slice("20", "Starting"), slice("50", "Quarantined")}
	}
	q := []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: "worker-a", Block: "b"}}, {Spec: v1alpha1.BlockQuarantineSpec{Node: "worker-b", Block: "b"}}}
	return []Kept{
		{Worker: "worker-a", Block: "b", Faults: []faultEntry{{"create/after-open", "kill"}, {"create/before-rename", "kill"}},
			Hits: []string{"create/after-open kill", "create/before-rename kill"}, Set: true, Restarts: 3, Slices: states(), Whole: true, Quarantines: q},
		{Worker: "worker-b", Block: "b", Faults: []faultEntry{{"journal/sync", "pause"}}, Hits: []string{"journal/sync pause"}, Set: true,
			Relay: []corev1.Pod{killedRelay()}, Slices: states(), Whole: true, Quarantines: q},
	}
}

func TestJudgeKept(t *testing.T) {
	freed := slice("60", "")
	for _, tt := range []struct {
		name        string
		change      func(a, b *Kept)
		kills, kept string
		why         string
	}{
		{"kept", func(*Kept, *Kept) {}, "holds", "holds", ""},
		{"free after the crash", func(a, _ *Kept) { a.Slices = append(a.Slices, freed) }, "holds", "fail", "published free at resourceVersion 60, after Quarantined"},
		{"Frozen after the crash", func(a, _ *Kept) { a.Slices[2] = slice("50", "Frozen") }, "holds", "fail", "published free at resourceVersion 50, after Starting"},
		{"free, watch cut", func(a, _ *Kept) { a.Slices, a.Whole = append(a.Slices, freed), false }, "holds", "fail", "the watch of the slices did not run throughout"},
		{"free, a point not hit", func(a, _ *Kept) { a.Slices, a.Hits = append(a.Slices, freed), a.Hits[:1] }, "holds", "fail", "published free"},
		{"a point not hit", func(a, _ *Kept) { a.Hits = a.Hits[:1] }, "void", "holds", ""},
		{"stops after the first point", func(a, _ *Kept) { a.Slices, a.Hits = a.Slices[:2], a.Hits[:1] }, "holds", "fail", "worker-a: b ends Starting"},
		{"ends Starting, no point hit", func(a, _ *Kept) { a.Slices, a.Hits = a.Slices[:2], nil }, "void", "void", "worker-a: b ends Starting"},
		{"free, relay not killed by the driver", func(_, b *Kept) { b.Slices, b.Set = append(b.Slices, freed), false }, "void", "void", "a scene that was not set"},
		{"ends Cooling", func(_, b *Kept) { b.Slices[2] = slice("50", "Cooling") }, "holds", "fail", "worker-b: b ends Cooling"},
		{"ends Cooling, watch cut", func(_, b *Kept) { b.Slices[2], b.Whole = slice("50", "Cooling"), false }, "holds", "void", "worker-b: b ends Cooling"},
		{"ends Starting, no restart after the last kill", func(a, _ *Kept) { a.Slices, a.Restarts = a.Slices[:2], 2 }, "void", "void", "worker-a: b ends Starting"},
		{"ends Starting, relay not seen killed", func(_, b *Kept) { b.Slices, b.Relay = b.Slices[:2], nil }, "void", "void", "worker-b: b ends Starting"},
		{"ends Starting, relay ended by itself", func(_, b *Kept) {
			b.Slices, b.Relay[0].Status.ContainerStatuses[0].State.Terminated.ExitCode = b.Slices[:2], 0
		}, "void", "void", "worker-b: b ends Starting"},
		{"no BlockQuarantine", func(a, _ *Kept) { a.Quarantines = a.Quarantines[1:] }, "holds", "fail", "worker-a: b has no BlockQuarantine"},
		{"BlockQuarantines not read", func(a, _ *Kept) { a.Quarantines = nil }, "holds", "void", "the BlockQuarantines were not read"},
		{"never held", func(a, _ *Kept) { a.Slices = a.Slices[:1] }, "holds", "void", "no version of the slices"},
		{"another block free", func(a, _ *Kept) {
			freed := slice("60", "")
			freed.Spec.Devices[0].Name = "c"
			a.Slices = append(a.Slices, freed)
		}, "holds", "holds", ""},
		{"no point", func(a, _ *Kept) { a.Faults = nil }, "void", "holds", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ks := kept()
			tt.change(&ks[0], &ks[1])
			obs := JudgeKept(ks)
			if kills, k := string(obs[0].Result), string(obs[1].Result); kills != tt.kills || k != tt.kept {
				t.Errorf("d03-kills %s, d03-kept %s, want %s and %s: %q %q", kills, k, tt.kills, tt.kept, obs[0].Reasons, obs[1].Reasons)
			}
			if !strings.Contains(strings.Join(reasons(obs[1]), "\n"), tt.why) {
				t.Errorf("d03-kept says %q, want %q in it", obs[1].Reasons, tt.why)
			}
		})
	}
	if v := verdict(JudgeKept(nil)); v != "INVALID" {
		t.Errorf("a run with no worker is %s, want INVALID", v)
	}
}
