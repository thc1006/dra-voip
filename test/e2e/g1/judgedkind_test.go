//go:build e2e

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
	"path/filepath"
	"reflect"
	"testing"
)

// TestJudged judges inputs of the judges' own tests from the file that
// judged saves, and wants what the judge says of the input itself.
func TestJudged(t *testing.T) {
	k := &caseRun{t: t, r: &VariantRun{}, dir: t.TempDir()}
	sameJudged(k, "shared", quarantined(), NoSecondPrepare, Quarantine)
	broken := quarantined()
	broken.Whole = false
	sameJudged(k, "broken", broken, NoSecondPrepare, Quarantine)
	sameJudged(k, "admin", admin(), AdminPrepare)
	sameJudged(k, "twice", twice(), TwoContainers)
	sameJudged(k, "added", added(), Add)
	if len(k.r.Files) != 5 {
		t.Errorf("run.json lists %d files, want 5", len(k.r.Files))
	}
	if left, _ := filepath.Glob(filepath.Join(k.dir, "judged", "*.tmp*")); left != nil {
		t.Errorf("left %v", left)
	}
}

func sameJudged[T any](k *caseRun, name string, in T, judges ...func(T) Observation) {
	k.t.Helper()
	got := judged(k, name, in)
	for i, judge := range judges {
		if g, want := judge(got), judge(in); !reflect.DeepEqual(g, want) {
			k.t.Errorf("%s, judge %d: got %+v, want %+v", name, i, g, want)
		}
	}
}
