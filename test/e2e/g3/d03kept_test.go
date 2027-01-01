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
	"os"
	"path/filepath"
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
			Hits: []string{"create/after-open kill", "create/before-rename kill"}, Set: true, Ends: Ends{Restarts: 3, Ended: 3}, Slices: states(), Whole: true, Quarantines: q},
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
		{"free, a point not hit", func(a, _ *Kept) {
			a.Slices, a.Hits, a.Ends = append(a.Slices, freed), a.Hits[:1], Ends{Restarts: 2, Ended: 2}
		}, "holds", "fail", "published free"},
		{"a point not hit", func(a, _ *Kept) { a.Hits, a.Ends = a.Hits[:1], Ends{Restarts: 2, Ended: 2} }, "void", "holds", ""},
		{"stops after the first point", func(a, _ *Kept) { a.Slices, a.Hits, a.Ends = a.Slices[:2], a.Hits[:1], Ends{Restarts: 2, Ended: 2} }, "holds", "fail", "worker-a: b ends Starting"},
		{"ends Starting, no point hit", func(a, _ *Kept) { a.Slices, a.Hits = a.Slices[:2], nil }, "void", "void", "worker-a: b ends Starting"},
		{"free, relay not killed by the driver", func(_, b *Kept) { b.Slices, b.Set = append(b.Slices, freed), false }, "void", "void", "a scene that was not set"},
		{"ends Cooling", func(_, b *Kept) { b.Slices[2] = slice("50", "Cooling") }, "holds", "fail", "worker-b: b ends Cooling"},
		{"ends Cooling, watch cut", func(_, b *Kept) { b.Slices[2], b.Whole = slice("50", "Cooling"), false }, "holds", "void", "worker-b: b ends Cooling"},
		{"ends Starting, no restart after the last kill", func(a, _ *Kept) { a.Slices, a.Restarts = a.Slices[:2], 2 }, "void", "void", "worker-a: b ends Starting"},
		{"ended once more by SIGKILL", func(a, _ *Kept) { a.Ends = Ends{Restarts: 4, Ended: 4} }, "void", "holds", ""},
		{"ended once more by itself", func(a, _ *Kept) { a.Ends = Ends{Restarts: 4, Ended: 4, Other: "Error, exit code 2"} }, "fail", "holds", ""},
		{"ended by itself beside a paused relay", func(_, b *Kept) { b.Ends = Ends{Restarts: 1, Ended: 1, Other: "Error, exit code 2"} }, "fail", "holds", ""},
		{"ended with 0 beside a paused relay", func(_, b *Kept) { b.Ends = Ends{Restarts: 1, Ended: 1, Other: "Completed, exit code 0"} }, "fail", "holds", ""},
		{"only stopped, no point hit", func(a, _ *Kept) { a.Hits, a.Ends = nil, Ends{Restarts: 1, Ended: 1} }, "void", "holds", ""},
		{"ended with 0, no point hit", func(a, _ *Kept) { a.Hits, a.Ends = nil, Ends{Restarts: 2, Ended: 2, Other: "Completed, exit code 0"} }, "fail", "holds", ""},
		{"ended by itself, no point hit", func(a, _ *Kept) { a.Hits, a.Ends = nil, Ends{Restarts: 2, Ended: 2, Other: "Error, exit code 2"} }, "fail", "holds", ""},
		{"ended with 0 after a kill", func(a, _ *Kept) { a.Ends = Ends{Restarts: 4, Ended: 4, Other: "Completed, exit code 0"} }, "fail", "holds", ""},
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
		{"no point", func(a, _ *Kept) { a.Faults, a.Other = nil, "Error, exit code 2" }, "fail", "holds", ""},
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

// writeKept writes the files of d03keptlab.sh for a good run of create.
func writeKept(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	keptFiles(t, dir, map[string]string{
		"variant": "create\n", "watch-whole": "", "worker-a/set": "", "worker-a/block": "b\n", "worker-a/killed.log": "killed\n",
		"worker-a/faults.json":           `[{"point": "create/after-open", "action": "kill", "count": 1}, {"point": "create/before-rename", "action": "kill", "count": 1}]`,
		"worker-a/fault-hits.log":        "create/after-open kill\ncreate/before-rename kill\n",
		"node-pods.json":                 `{"items": [{"spec": {"nodeName": "worker-a"}, "status": {"containerStatuses": [{"restartCount": 3}]}}]}`,
		"blockquarantines.json":          `{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b"}}]}`,
		"endpointownerships-before.json": `{"kind": "List", "items": [{"kind": "EndpointOwnership"}]}`,
		"endpointownerships-after.json":  `{"kind": "List", "items": [{"kind": "EndpointOwnership"}]}`,
	})
	var versions []any
	for _, s := range kept()[0].Slices {
		s.Spec.NodeName = new("worker-a")
		versions = append(versions, s)
	}
	watchFile(t, filepath.Join(dir, "slices-watch.json"), versions...)
	watchFile(t, filepath.Join(dir, "pods-watch.json"), pod("relay-1", "40", "worker-a", false))
	return dir
}

// keptFiles writes files by their names in dir.
func keptFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func keptVerdict(t *testing.T, dir string) string {
	t.Helper()
	obs, err := D03(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 3 || obs[1].Kind != "d03-kept" {
		t.Fatalf("D03 judged %v, want d03-kills, d03-kept and d03-files", obs)
	}
	return verdict(obs)
}

// A run is PASS with each file whole, and INVALID with one of them missing
// or cut. A block published free is FAIL all the same.
func TestD03KeptFiles(t *testing.T) {
	if v := keptVerdict(t, writeKept(t)); v != "PASS" {
		t.Errorf("a good run is %s, want PASS", v)
	}
	for _, f := range []string{"watch-whole", "worker-a/set", "worker-a/block", "worker-a/killed.log", "worker-a/faults.json", "worker-a/fault-hits.log", "node-pods.json",
		"blockquarantines.json", "endpointownerships-before.json", "endpointownerships-after.json", "slices-watch.json", "pods-watch.json"} {
		dir := writeKept(t)
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		if v := keptVerdict(t, dir); v != "INVALID" {
			t.Errorf("without %s the run is %s, want INVALID", f, v)
		}
		if f == "watch-whole" || f == "worker-a/set" {
			continue // they are empty
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if v := keptVerdict(t, dir); v != "INVALID" {
			t.Errorf("with %s empty the run is %s, want INVALID", f, v)
		}
	}
	for f, text := range map[string]string{"variant": "other\n", "worker-a/faults.json": `[{"point": "create/after-open", "action": "kill", "count": 1}]`,
		"endpointownerships-before.json": `{"kind": "List", "items": []}`, "endpointownerships-after.json": `{"kind": "List", "items": []}`} {
		dir := writeKept(t)
		keptFiles(t, dir, map[string]string{f: text})
		if v := keptVerdict(t, dir); v != "INVALID" {
			t.Errorf("with %q in %s the run is %s, want INVALID", text, f, v)
		}
	}
	dir := writeKept(t)
	other := `{"items": [{"spec": {"nodeName": "worker-b"}, "status": {"containerStatuses": [{"restartCount": 3}]}}]}`
	keptFiles(t, dir, map[string]string{"node-pods.json": other})
	if v := keptVerdict(t, dir); v != "INVALID" {
		t.Errorf("with the restarts on the other worker the run is %s, want INVALID", v)
	}
	dir = writeKept(t)
	free := slice("60", "")
	free.Spec.NodeName = new("worker-a")
	held := kept()[0].Slices[2]
	held.Spec.NodeName = new("worker-a")
	watchFile(t, filepath.Join(dir, "slices-watch.json"), held, free)
	if err := os.Remove(filepath.Join(dir, "node-pods.json")); err != nil {
		t.Fatal(err)
	}
	if v := keptVerdict(t, dir); v != "FAIL" {
		t.Errorf("with the block published free and node-pods.json missing the run is %s, want FAIL", v)
	}
}

// journal needs the files of both workers, and each worker's own relay
// killed.
func TestD03KeptFilesOfBothWorkers(t *testing.T) {
	journal := func(relays ...any) string {
		dir := writeKept(t)
		keptFiles(t, dir, map[string]string{
			"variant": "journal\n", "node-pods.json": `{"items": [{}]}`, "worker-b/set": "", "worker-b/block": "b\n", "worker-b/killed.log": "killed\n",
			"worker-a/faults.json": `[{"point": "journal/write", "action": "pause"}]`, "worker-a/fault-hits.log": "journal/write pause\n",
			"worker-b/faults.json": `[{"point": "journal/sync", "action": "pause"}]`, "worker-b/fault-hits.log": "journal/sync pause\n",
			"blockquarantines.json": `{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b"}}, {"spec": {"node": "worker-b", "block": "b"}}]}`,
		})
		var versions []any
		for _, w := range []string{"worker-a", "worker-b"} {
			for _, s := range kept()[0].Slices {
				s.Spec.NodeName = &w
				versions = append(versions, s)
			}
		}
		watchFile(t, filepath.Join(dir, "slices-watch.json"), versions...)
		watchFile(t, filepath.Join(dir, "pods-watch.json"), relays...)
		return dir
	}
	relay1 := killedRelay()
	relay1.Name, relay1.Spec.NodeName = "relay-1", "worker-a"
	if v := keptVerdict(t, journal(relay1, killedRelay())); v != "PASS" {
		t.Errorf("a good run is %s, want PASS", v)
	}
	if v := keptVerdict(t, journal(relay1, pod("relay-2", "40", "worker-b", true))); v != "INVALID" {
		t.Errorf("with only relay-1 killed the run is %s, want INVALID", v)
	}
	dir := journal(relay1, killedRelay())
	if err := os.RemoveAll(filepath.Join(dir, "worker-b")); err != nil {
		t.Fatal(err)
	}
	if v := keptVerdict(t, dir); v != "INVALID" {
		t.Errorf("without worker-b's files the run is %s, want INVALID", v)
	}
}
