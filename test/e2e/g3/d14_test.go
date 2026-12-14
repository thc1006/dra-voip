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
	"os"
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func bq(name, node, block, reason string) v1alpha1.BlockQuarantine {
	return v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.BlockQuarantineSpec{Node: node, Block: block, Reason: reason}}
}

func TestStaleReason(t *testing.T) {
	old := bq("q0", "w", "b1", "ForeignSocket")
	tests := []struct {
		name          string
		blocks        []string
		before, after []v1alpha1.BlockQuarantine
		want          runjson.JudgmentResult
	}{
		{"row 13", []string{"b1", "b2"}, nil, []v1alpha1.BlockQuarantine{bq("q1", "w", "b1", "LocalStateStale"), bq("q2", "w", "b2", "LocalStateStale")}, "holds"},
		{"row 10 after an old one", []string{"b1"}, []v1alpha1.BlockQuarantine{old}, []v1alpha1.BlockQuarantine{old, bq("q1", "w", "b1", "DuplicateIdentity")}, "holds"},
		{"another reason", []string{"b1"}, nil, []v1alpha1.BlockQuarantine{bq("q1", "w", "b1", "LocalStateUntrusted")}, "fail"},
		{"only the old one", []string{"b1"}, []v1alpha1.BlockQuarantine{old}, []v1alpha1.BlockQuarantine{old}, "fail"},
		{"another node", []string{"b1"}, nil, []v1alpha1.BlockQuarantine{bq("q1", "w2", "b1", "LocalStateStale")}, "fail"},
		{"no blocks", nil, nil, nil, "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StaleReason("w", tt.blocks, tt.before, tt.after); got.Result != tt.want {
				t.Errorf("StaleReason() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writeD14 writes the files of a run of d14.sh in which relay-1 got the
// worker's block after the copy and the node quarantined it for row 13.
func writeD14(t *testing.T, epochs string) string {
	t.Helper()
	dir := t.TempDir()
	eo := func(gen int) string {
		return fmt.Sprintf(`{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":%d}}`, gen)
	}
	files := map[string]string{
		"eo-copy.json": eo(1), "eo-granted.json": eo(3), "eo-after.json": eo(3),
		"relayepochs-copy.json":        `{"items":[` + epochs + `]}`,
		"blockquarantines-before.json": `{"items":[]}`,
		"blockquarantines-after.json":  `{"items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"LocalStateStale"}}]}`,
		"relay-1-after.json":           `{"status":{"phase":"Failed"}}`,
		"node-after.log":               `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n",
		"slices-watch.json": `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Starting","effect":"NoSchedule"}]}]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Quarantined","effect":"NoSchedule"}]}]}}}`,
		"node-back": "", "watch-whole": "",
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestD14(t *testing.T) {
	tests := []struct {
		name   string
		epochs string
		want   []runjson.JudgmentResult
	}{
		{"stale state quarantined", "", []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"copy after the grant", `{"metadata":{"name":"e1"}}`, []runjson.JudgmentResult{"void", "holds", "holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := D14(writeD14(t, tt.epochs))
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D14() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

func TestD14MissingFile(t *testing.T) {
	dir := writeD14(t, "")
	if err := os.Remove(filepath.Join(dir, "eo-after.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := D14(dir); err == nil {
		t.Error("D14() of a run without eo-after.json gave no error")
	}
}
