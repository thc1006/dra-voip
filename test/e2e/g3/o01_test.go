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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// o01Files is a run of o01lab.sh: a call from second 100 to 220, the cordon
// at 110, the drain at 120 and the uncordon at 300, after which relay-w gets
// its node.
func o01Files() map[string]string {
	const call = `{"start": "1970-01-01T00:06:00Z", "smoke": [{"name": "tone", "ok": true}],
  "captureHealth": [{"capture": "bridge", "ready": {"ok": true}, "stop": {"ok": true}, "drops": {"ok": true}}],
  "ngRequests": [{"command": "answer", "at": "1970-01-01T00:01:40Z"}, {"command": "delete", "at": "1970-01-01T00:03:40Z"}],
  "directions": [{"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}, {"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}]}`
	return map[string]string{
		"marks.tsv":                   "cordon\t110.5\ndrain\t120.5\nuncordon\t300.5\n",
		"commands.jsonl":              stepLines("maintenance", -1),
		"pods-watch.jsonl":            podLine(130, "") + podLine(301, "worker-a"),
		"pods-whole":                  "",
		"blockquarantines.json":       `{"kind": "List", "items": [{"spec": {"node": "worker-b", "block": "b9"}}]}`,
		"call/run.json":               call,
		"call-after/run.json":         call,
		"claim-1.json":                `{"metadata": {"uid": "u1"}}`,
		"claim-w.json":                `{"metadata": {"uid": "u2"}}`,
		"call-relayepochs.json":       `{"items": [{"spec": {"node": "worker-a", "claimUID": "u1", "setID": 1}}]}`,
		"call-after-relayepochs.json": `{"items": [{"spec": {"node": "worker-a", "claimUID": "u1", "setID": 1}}, {"spec": {"node": "worker-a", "claimUID": "u2", "setID": 2}}]}`,
		"call/topology.json":          `{"Sets": {"ua-a": 1}}`,
		"call-after/topology.json":    `{"Sets": {"ua-a": 2}}`,
	}
}

func podLine(at int, node string) string {
	return fmt.Sprintf(`{"at": %d.25, "event": {"type": "MODIFIED", "object": {"metadata": {"name": "relay-w"}, "spec": {"nodeName": %q}}}}`+"\n", at, node)
}

// judgeO01 judges files, with those of change in their place, as a run of
// variant. "-" removes a file.
func judgeO01(t *testing.T, variant string, files, change map[string]string) map[string]runjson.JudgmentResult {
	t.Helper()
	for name, b := range change {
		if files[name] = b; b == "-" {
			delete(files, name)
		}
	}
	dir := filepath.Join(t.TempDir(), variant)
	for name, b := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	obs, err := O01(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]runjson.JudgmentResult{}
	for _, o := range obs {
		got[string(o.Kind)] = o.Result
	}
	return got
}

// A violation fails its observation with the rest of the evidence whole, and
// also with another file cut. Without its file an observation is void.
func TestO01(t *testing.T) {
	const cut = `{"items": [`
	lossyFirst := strings.Replace(o01Files()["call/run.json"], `"lost": 0`, `"lost": 1`, 1)
	lossy := strings.Replace(o01Files()["call-after/run.json"], `"lost": 0`, `"lost": 1`, 1)
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  map[string]runjson.JudgmentResult
	}{
		{"whole", nil, nil},
		{"no commands", map[string]string{"commands.jsonl": ""}, map[string]runjson.JudgmentResult{"o01-guide": "void"}},
		{"relay-w not seen before the uncordon", map[string]string{"pods-watch.jsonl": podLine(301, "worker-a")}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"relay-w without a node only after the uncordon", map[string]string{"pods-watch.jsonl": podLine(301, "") + podLine(302, "worker-a")}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"relay-w not seen", map[string]string{"pods-watch.jsonl": `{"at": 130.25, "event": {}}`}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"relay-w placed early, the marks cut", map[string]string{"pods-watch.jsonl": podLine(130, "") + podLine(200, "worker-a"), "marks.tsv": "cordon\t110.5\ndrain\t120.5\nuncordon\t30"},
			map[string]runjson.JudgmentResult{"o01-precondition": "void", "o01-waited": "void", "o01-relays": "void"}},
		{"relay-w placed early", map[string]string{"pods-watch.jsonl": podLine(200, "worker-a")}, map[string]runjson.JudgmentResult{"o01-waited": "fail"}},
		{"relay-w placed early, the watch cut", map[string]string{"pods-watch.jsonl": podLine(200, "worker-a") + cut, "pods-whole": "-"}, map[string]runjson.JudgmentResult{"o01-waited": "fail"}},
		{"another Pod placed early", map[string]string{"pods-watch.jsonl": podLine(130, "") + strings.Replace(podLine(200, "worker-a"), "relay-w", "relay-x", 1) + podLine(301, "worker-a")}, nil},
		{"relay-w never placed", map[string]string{"pods-watch.jsonl": podLine(130, "")}, map[string]runjson.JudgmentResult{"o01-waited": "fail"}},
		{"relay-w never placed, the watch ended early", map[string]string{"pods-watch.jsonl": podLine(130, ""), "pods-whole": "-"}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"no watch", map[string]string{"pods-watch.jsonl": "-"}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"the watch cut", map[string]string{"pods-watch.jsonl": podLine(130, "") + podLine(301, "worker-a") + cut}, map[string]runjson.JudgmentResult{"o01-waited": "void"}},
		{"a packet of the first call lost", map[string]string{"call/run.json": lossyFirst}, map[string]runjson.JudgmentResult{"o01-call-kept": "fail"}},
		{"a packet of the first call lost, the marks cut", map[string]string{"call/run.json": lossyFirst, "marks.tsv": "cordon\t11"},
			map[string]runjson.JudgmentResult{"o01-precondition": "", "o01-setup": "void", "o01-call-kept": "fail", "o01-waited": "void", "o01-relays": "void"}},
		{"the first call to another relay", map[string]string{"call/topology.json": `{"Sets": {"ua-a": 2}}`}, map[string]runjson.JudgmentResult{"o01-relays": "fail"}},
		{"the second call to another relay, the first's topology cut", map[string]string{"call-after/topology.json": `{"Sets": {"ua-a": 1}}`, "call/topology.json": cut}, map[string]runjson.JudgmentResult{"o01-relays": "fail"}},
		{"relay-w on another node", map[string]string{"call-after-relayepochs.json": `{"items": [{"spec": {"node": "worker-b", "claimUID": "u2", "setID": 2}}]}`}, map[string]runjson.JudgmentResult{"o01-relays": "fail"}},
		{"no RelayEpoch of relay-w", map[string]string{"call-after-relayepochs.json": `{"items": [{"spec": {"node": "worker-a", "setID": 2}}]}`, "claim-w.json": "{}"}, map[string]runjson.JudgmentResult{"o01-relays": "void"}},
		{"a second call before the uncordon", map[string]string{"marks.tsv": "cordon\t110.5\ndrain\t120.5\nuncordon\t400.5\n", "pods-watch.jsonl": podLine(130, "") + podLine(401, "worker-a")}, map[string]runjson.JudgmentResult{"o01-relays": "void"}},
		{"a quarantine", map[string]string{"blockquarantines.json": `{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b1"}}]}`}, map[string]runjson.JudgmentResult{"o01-blocks-kept": "fail"}},
		{"the quarantines cut", map[string]string{"blockquarantines.json": cut}, map[string]runjson.JudgmentResult{"o01-blocks-kept": "void"}},
		{"a packet of the second call lost", map[string]string{"call-after/run.json": lossy}, map[string]runjson.JudgmentResult{"o01-call-after": "fail"}},
		{"no second call", map[string]string{"call-after/run.json": "-"}, map[string]runjson.JudgmentResult{"o01-call-after": "void", "o01-relays": "void"}},
		{"the drain after the call", map[string]string{"marks.tsv": "cordon\t110.5\ndrain\t230.5\nuncordon\t300.5\n"}, map[string]runjson.JudgmentResult{"o01-precondition": "void"}},
		{"no marks", map[string]string{"marks.tsv": "-"}, map[string]runjson.JudgmentResult{"o01-precondition": "void", "o01-waited": "void", "o01-relays": "void"}},
		{"no marks and a call without evidence", map[string]string{"marks.tsv": "-", "call/run.json": "{}"},
			map[string]runjson.JudgmentResult{"o01-precondition": "void", "o01-call-kept": "void", "o01-waited": "void", "o01-relays": "void"}},
		{"no marks beside a quarantine", map[string]string{"marks.tsv": "-", "blockquarantines.json": `{"kind": "List", "items": [{"spec": {"node": "worker-a"}}]}`},
			map[string]runjson.JudgmentResult{"o01-precondition": "", "o01-setup": "void", "o01-waited": "void", "o01-blocks-kept": "fail", "o01-relays": "void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := map[string]runjson.JudgmentResult{"o01-precondition": "holds", "o01-guide": "holds", "o01-call-kept": "holds", "o01-relays": "holds",
				"o01-waited": "holds", "o01-blocks-kept": "holds", "o01-call-after": "holds"}
			maps.Copy(want, tt.want)
			maps.DeleteFunc(want, func(_ string, r runjson.JudgmentResult) bool { return r == "" })
			if got := judgeO01(t, "maintenance", o01Files(), tt.files); !maps.Equal(got, want) {
				t.Errorf("O01() = %v, want %v", got, want)
			}
		})
	}
}

// Without a list in blockquarantines.json nothing says that no block was
// quarantined.
func TestO01NoList(t *testing.T) {
	for _, b := range []string{"{}", "null", `{"kind": "List"}`, `{"kind": "List", "items": null}`, `{"items": []}`, `{"kind": "Status", "status": "Failure", "reason": "Forbidden"}`} {
		if got := judgeO01(t, "maintenance", o01Files(), map[string]string{"blockquarantines.json": b})["o01-blocks-kept"]; got != "void" {
			t.Errorf("blockquarantines.json %s: o01-blocks-kept is %s, want void", b, got)
		}
	}
	if got := judgeO01(t, "maintenance", o01Files(), map[string]string{"blockquarantines.json": `{"kind": "List", "items": []}`})["o01-blocks-kept"]; got != "holds" {
		t.Errorf("an empty list: o01-blocks-kept is %s, want holds", got)
	}
}

func TestO01Variant(t *testing.T) {
	if obs, err := O01(filepath.Join(t.TempDir(), "x")); err == nil {
		t.Errorf("O01() of variant x = %v, want an error", obs)
	}
}
