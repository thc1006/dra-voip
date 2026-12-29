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

package g2

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// WriteKindRun records the seed and the blocks of manifests.yaml, all of
// both workers, and leaves no run.json where the judges look for the lab's.
func TestWriteKindRun(t *testing.T) {
	manifests, err := os.ReadFile("testdata/m21/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifests.yaml"), manifests, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteKindRun(dir, "path", 1797481862, "c0ffee"); err != nil {
		t.Fatal(err)
	}
	var got kindRun
	if err := ReadJSON(dir, "record/run.json", &got); err != nil {
		t.Fatal(err)
	}
	if got.Case != "path" || got.Purpose != "check" || got.Environment != "kind" || got.Seed != 1797481862 || got.Commit != "c0ffee" {
		t.Errorf("run.json = %+v, want a check of path on kind with seed 1797481862 at c0ffee", got)
	}
	eos := lab5aAllocation(t).eos.Items
	if want := slices.Concat(eos[0].Spec.Blocks, eos[1].Spec.Blocks); !slices.Equal(got.Blocks, want) {
		t.Errorf("blocks %+v, want %+v", got.Blocks, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json")); !os.IsNotExist(err) {
		t.Errorf("run.json in the run's directory: %v, want none", err)
	}
}

func TestWriteKindRunWithoutBlocks(t *testing.T) {
	for manifests, want := range map[string]string{"# seed 7\n": "manifests.yaml has no block", "spec: [": "manifests.yaml: "} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "manifests.yaml"), []byte(manifests), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := WriteKindRun(dir, "path", 7, "c0ffee"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("manifests.yaml %q: error %v, want %q", manifests, err, want)
		}
	}
}
