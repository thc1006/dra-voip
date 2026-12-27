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

// retireFiles is a run of the variant retire: b1 is retired at second 150.
func retireFiles() map[string]string {
	files := o01Files()
	maps.Copy(files, map[string]string{
		"block":                          "b1\n",
		"commands.jsonl":                 stepLines("retire", -1),
		"marks.tsv":                      "retired\t150.5\n",
		"blockquarantines.json":          `{"items": [{"spec": {"block": "b1", "reason": "ForcedStop"}}]}`,
		"record-after.json":              `{"spec": {"blocks": [{"name": "b1", "kamailioSetID": 7, "retired": true}, {"name": "b2", "kamailioSetID": 8}]}, "status": {"retiredBlocks": [{"name": "b1"}]}}`,
		"call-after-setauthorities.json": `{"items": [{"spec": {"setID": 7, "disabled": true}}, {"spec": {"setID": 8}}]}`,
		"resourceslices-watch.jsonl":     sliceLine(100, "b1") + sliceLine(149, "b3") + sliceLine(200, "b2"),
		"resourceslices-whole":           "",
		"claim-w.json":                   `{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b2"}]}}}}`,
	})
	return files
}

func sliceLine(at int, block string) string {
	return fmt.Sprintf(`{"at": %d.25, "event": {"type": "MODIFIED", "object": {"spec": {"devices": [{"name": %q}]}}}}`+"\n", at, block)
}

func TestO01Retire(t *testing.T) {
	const cut = `{"items": [`
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  map[string]runjson.JudgmentResult
	}{
		{"whole", nil, nil},
		{"published again", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + sliceLine(200, "b1")}, map[string]runjson.JudgmentResult{"o01-not-published": "fail"}},
		{"published again, the watch and the record cut", map[string]string{"resourceslices-watch.jsonl": sliceLine(200, "b1") + cut, "record-after.json": cut},
			map[string]runjson.JudgmentResult{"o01-not-published": "fail", "o01-retired": "void", "o01-new-block": "void"}},
		{"never seen to leave", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1")}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"left after the mark", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + sliceLine(200, "b2")}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"another slice without the block", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + strings.Replace(sliceLine(149, "b2"), `"spec"`, `"metadata": {"name": "other"}, "spec"`, 1)}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"left and came back before the mark", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + sliceLine(120, "b2") + sliceLine(140, "b1")}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"left with its slice", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + strings.Replace(sliceLine(149, "b1"), "MODIFIED", "DELETED", 1)}, nil},
		{"its slice deleted later", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b1") + sliceLine(149, "b2") + strings.Replace(sliceLine(200, "b1"), "MODIFIED", "DELETED", 1)}, nil},
		{"never published", map[string]string{"resourceslices-watch.jsonl": sliceLine(100, "b2")}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"the watch ended early", map[string]string{"resourceslices-whole": "-"}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"no watch", map[string]string{"resourceslices-watch.jsonl": "-"}, map[string]runjson.JudgmentResult{"o01-not-published": "void"}},
		{"no marks", map[string]string{"marks.tsv": "-"}, map[string]runjson.JudgmentResult{"o01-not-published": "void", "o01-relays": "void"}},
		{"no mark of the retirement", map[string]string{"marks.tsv": "cordon\t110.5\n"}, map[string]runjson.JudgmentResult{"o01-not-published": "void", "o01-relays": "void"}},
		{"not marked retired", map[string]string{"record-after.json": `{"spec": {"blocks": [{"name": "b1", "kamailioSetID": 7}, {"name": "b2"}]}, "status": {"retiredBlocks": [{"name": "b1"}]}}`},
			map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"not reported retired, the sets cut", map[string]string{"record-after.json": `{"spec": {"blocks": [{"name": "b1", "kamailioSetID": 7, "retired": true}, {"name": "b2"}]}}`, "call-after-setauthorities.json": cut},
			map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"another block reported retired", map[string]string{"record-after.json": `{"spec": {"blocks": [{"name": "b1", "kamailioSetID": 7, "retired": true}, {"name": "b2"}]}, "status": {"retiredBlocks": [{"name": "b9"}]}}`},
			map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"reported retired clean", map[string]string{"record-after.json": `{"spec": {"blocks": [{"name": "b1", "kamailioSetID": 7, "retired": true}, {"name": "b2"}]}, "status": {"retiredBlocks": [{"name": "b1", "clean": true}]}}`},
			map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"another set disabled", map[string]string{"call-after-setauthorities.json": `{"items": [{"spec": {"setID": 8, "disabled": true}}, {"spec": {"setID": 7}}]}`}, map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"relay-w on the retired block, the sets cut", map[string]string{"claim-w.json": `{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}`, "call-after-setauthorities.json": cut},
			map[string]runjson.JudgmentResult{"o01-new-block": "fail", "o01-retired": "void"}},
		{"relay-w on the retired block, the record cut", map[string]string{"claim-w.json": `{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}`, "record-after.json": cut},
			map[string]runjson.JudgmentResult{"o01-new-block": "fail", "o01-retired": "void"}},
		{"relay-w on a retired block that is not the run's", map[string]string{"claim-w.json": `{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b0"}]}}}}`,
			"record-after.json": `{"spec": {"blocks": [{"name": "b0", "retired": true}, {"name": "b1", "kamailioSetID": 7, "retired": true}]}, "status": {"retiredBlocks": [{"name": "b1"}]}}`}, map[string]runjson.JudgmentResult{"o01-new-block": "fail"}},
		{"relay-w on a block of no record", map[string]string{"claim-w.json": `{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b9"}]}}}}`}, map[string]runjson.JudgmentResult{"o01-new-block": "fail"}},
		{"relay-w's claim without a block", map[string]string{"claim-w.json": `{"metadata": {"uid": "u2"}}`}, map[string]runjson.JudgmentResult{"o01-new-block": "void"}},
		{"no claim of relay-w", map[string]string{"claim-w.json": "-"}, map[string]runjson.JudgmentResult{"o01-new-block": "void", "o01-relays": "void"}},
		{"the set enabled", map[string]string{"call-after-setauthorities.json": `{"items": [{"spec": {"setID": 7}}]}`}, map[string]runjson.JudgmentResult{"o01-retired": "fail"}},
		{"the set missing", map[string]string{"call-after-setauthorities.json": `{"items": []}`}, map[string]runjson.JudgmentResult{"o01-retired": "void"}},
		{"no quarantine", map[string]string{"blockquarantines.json": `{"items": [{"spec": {"block": "b2", "reason": "ForcedStop"}}]}`}, map[string]runjson.JudgmentResult{"o01-precondition": "void"}},
		{"another reason", map[string]string{"blockquarantines.json": `{"items": [{"spec": {"block": "b1", "reason": "CleaningDeadline"}}]}`}, map[string]runjson.JudgmentResult{"o01-precondition": "void"}},
		{"published again beside no quarantines", map[string]string{"blockquarantines.json": "-", "resourceslices-watch.jsonl": sliceLine(200, "b1")},
			map[string]runjson.JudgmentResult{"o01-precondition": "", "o01-setup": "void", "o01-not-published": "fail"}},
		{"no block", map[string]string{"block": "-"}, map[string]runjson.JudgmentResult{"o01-precondition": "void", "o01-retired": "void", "o01-not-published": "void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := map[string]runjson.JudgmentResult{"o01-precondition": "holds", "o01-guide": "holds", "o01-retired": "holds", "o01-not-published": "holds", "o01-new-block": "holds", "o01-call-after": "holds", "o01-relays": "holds"}
			maps.Copy(want, tt.want)
			maps.DeleteFunc(want, func(_ string, r runjson.JudgmentResult) bool { return r == "" })
			if got := judgeO01(t, "retire", retireFiles(), tt.files); !maps.Equal(got, want) {
				t.Errorf("O01() = %v, want %v", got, want)
			}
		})
	}
}
