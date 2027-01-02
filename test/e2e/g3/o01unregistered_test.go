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
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// stateLine is an event at second at of a slice that has b1 in state.
func stateLine(at int, state string) string {
	return fmt.Sprintf(`{"at": %d.25, "event": {"type": "MODIFIED", "object": {"spec": {"devices": [{"name": "b1", "taints": [{"key": "dra.voip/state", "value": %q}]}]}}}}`+"\n", at, state)
}

// unregisteredFiles is a run of the variant unregistered: b1 cools at second
// 100, its RelayEpoch is gone at 110, the retirement begins at 200 and has b1
// out of the slice at 230.
func unregisteredFiles() map[string]string {
	const epoch = `{"metadata": {"uid": "e1"}, "spec": {"block": "b1"}, "status": {"node": {"phase": "%s"}}}`
	files := retireFiles()
	maps.Copy(files, map[string]string{
		"commands.jsonl":             stepLines("unregistered", -1),
		"marks.tsv":                  "cordon\t90.5\ngone\t110.5\nretire\t200.5\nretired\t230.5\n",
		"blockquarantines.json":      `{"kind": "List", "items": [{"spec": {"node": "worker-b", "block": "b9"}}]}`,
		"resourceslices-watch.jsonl": stateLine(95, "Cleaning") + stateLine(100, "Cooling") + sliceLine(229, "b3") + sliceLine(250, "b2"),
		"relayepoch-ready.json":      fmt.Sprintf(epoch, "Registrable"),
		"relayepoch-ended.json":      fmt.Sprintf(epoch, "Ended"),
	})
	return files
}

// A violation fails its observation with the rest of the evidence whole, and
// also with another file cut. Without its file an observation is void.
func TestO01Unregistered(t *testing.T) {
	const cut = `{"items": [`
	type results = map[string]runjson.JudgmentResult
	good := unregisteredFiles()
	watch := func(lines ...string) map[string]string {
		return map[string]string{"resourceslices-watch.jsonl": strings.Join(lines, "")}
	}
	with := func(files map[string]string, name, s string) map[string]string {
		files[name] = s
		return files
	}
	named := func(line, name string) string {
		return strings.Replace(line, `"spec"`, fmt.Sprintf(`"metadata": {"name": %q}, "spec"`, name), 1)
	}
	deleted := func(line string) string { return strings.Replace(line, "MODIFIED", "DELETED", 1) }
	left := sliceLine(229, "b3")
	registered := strings.Replace(good["relayepoch-ended.json"], `"status": {`, `"status": {"kamailio": {"registered": true}, `, 1)
	quarantine := `{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b1"}}]}`
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  results
	}{
		{"whole", nil, nil},
		{"Cooling just as its RelayEpoch was gone", watch(stateLine(95, "Cleaning"), strings.Replace(stateLine(110, "Cooling"), "110.25", "110.5", 1), left, sliceLine(250, "b2")), nil},
		{"no commands", map[string]string{"commands.jsonl": "-"}, results{"o01-guide": "void"}},
		{"back in service", watch(stateLine(100, "Cooling"), sliceLine(130, "b1"), left), results{"o01-cooling": "fail"}},
		{"back in service, the watch cut", with(watch(stateLine(100, "Cooling"), sliceLine(130, "b1"), left, cut), "resourceslices-whole", "-"),
			results{"o01-cooling": "fail", "o01-not-published": "void"}},
		{"back in service and never retired", with(watch(stateLine(100, "Cooling"), sliceLine(130, "b1")), "marks.tsv", "gone\t110.5\n"),
			results{"o01-cooling": "fail", "o01-not-published": "void", "o01-relays": "void"}},
		{"quarantined", with(watch(stateLine(100, "Cooling"), stateLine(130, "Quarantined"), left), "blockquarantines.json", quarantine), results{"o01-cooling": "fail", "o01-blocks-kept": "fail"}},
		{"the quarantines cut", map[string]string{"blockquarantines.json": cut}, results{"o01-blocks-kept": "void"}},
		{"back in service before its RelayEpoch was gone", watch(stateLine(100, "Cooling"), sliceLine(105, "b1"), left), results{"o01-cooling": "void"}},
		{"out of its slice", watch(stateLine(100, "Cooling"), sliceLine(130, "b3"), left), results{"o01-cooling": "fail"}},
		{"out of its slice, the watch cut", with(watch(stateLine(100, "Cooling"), sliceLine(130, "b3"), cut), "resourceslices-whole", "-"),
			results{"o01-cooling": "fail", "o01-not-published": "void"}},
		{"its slice deleted", watch(stateLine(100, "Cooling"), deleted(stateLine(130, "Cooling"))), results{"o01-cooling": "fail"}},
		{"out of its slice before its RelayEpoch was gone", watch(stateLine(100, "Cooling"), sliceLine(105, "b3"), left), results{"o01-cooling": "void"}},
		{"in a new slice before the old one is deleted", watch(named(stateLine(100, "Cooling"), "x"), named(stateLine(130, "Cooling"), "y"), named(deleted(stateLine(131, "Cooling")), "x"),
			named(sliceLine(229, "b3"), "y")), nil},
		{"back in service in another slice", watch(named(stateLine(100, "Cooling"), "x"), named(sliceLine(130, "b1"), "y"), named(left, "x"), named(left, "y")), results{"o01-cooling": "fail"}},
		{"not seen to cool", watch(sliceLine(130, "b1"), left), results{"o01-cooling": "void"}},
		{"retired early", map[string]string{"marks.tsv": "gone\t110.5\nretire\t170.25\nretired\t230.5\n"}, results{"o01-cooling": "void"}},
		{"the watch ended early", map[string]string{"resourceslices-whole": "-"}, results{"o01-cooling": "void", "o01-not-published": "void"}},
		{"no watch", map[string]string{"resourceslices-watch.jsonl": "-"}, results{"o01-cooling": "void", "o01-not-published": "void"}},
		{"no marks", map[string]string{"marks.tsv": "-"}, results{"o01-cooling": "void", "o01-not-published": "void", "o01-relays": "void"}},
		{"retired clean", map[string]string{"record-after.json": strings.Replace(good["record-after.json"], `"retiredBlocks": [{"name": "b1"`, `"retiredBlocks": [{"name": "b1", "clean": true`, 1)}, results{"o01-retired": "fail"}},
		{"never ready to register", map[string]string{"relayepoch-ready.json": good["relayepoch-ended.json"]}, results{"o01-precondition": "void"}},
		{"not ended", map[string]string{"relayepoch-ended.json": good["relayepoch-ready.json"]}, results{"o01-precondition": "void"}},
		{"registered", map[string]string{"relayepoch-ended.json": registered}, results{"o01-precondition": "void"}},
		{"a candidate", map[string]string{"relayepoch-ended.json": strings.Replace(registered, "registered", "candidate", 1)}, results{"o01-precondition": "void"}},
		{"another RelayEpoch", map[string]string{"relayepoch-ended.json": strings.Replace(good["relayepoch-ended.json"], "e1", "e2", 1)}, results{"o01-precondition": "void"}},
		{"another block", map[string]string{"block": "b0\n"}, results{"o01-precondition": "void", "o01-cooling": "void", "o01-not-published": "void", "o01-retired": "void"}},
		{"no RelayEpoch", map[string]string{"relayepoch-ready.json": "-"}, results{"o01-precondition": "void"}},
		{"back in service beside no RelayEpoch", with(watch(stateLine(100, "Cooling"), sliceLine(130, "b1"), left), "relayepoch-ended.json", cut),
			results{"o01-precondition": "", "o01-setup": "void", "o01-cooling": "fail"}},
		{"no block", map[string]string{"block": "-"}, results{"o01-precondition": "void", "o01-cooling": "void", "o01-not-published": "void", "o01-retired": "void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := results{"o01-precondition": "holds", "o01-guide": "holds", "o01-retired": "holds", "o01-not-published": "holds", "o01-call-after": "holds",
				"o01-new-block": "holds", "o01-relays": "holds", "o01-cooling": "holds", "o01-blocks-kept": "holds"}
			maps.Copy(want, tt.want)
			maps.DeleteFunc(want, func(_ string, r runjson.JudgmentResult) bool { return r == "" })
			if got := judgeO01(t, "unregistered", unregisteredFiles(), tt.files); !maps.Equal(got, want) {
				t.Errorf("O01() = %v, want %v", got, want)
			}
		})
	}
}
