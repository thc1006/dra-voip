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
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestStageJudgment(t *testing.T) {
	for name, tc := range map[string]struct {
		dirty bool
		want  runjson.JudgmentResult
	}{"the stage's g0run": {false, "holds"}, "with uncommitted changes": {true, "void"}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "commit"), []byte("c0ffee\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if j := StageJudgment(dir, runjson.Run{Commits: runjson.Commits{Test: "c0ffee", TestDirty: tc.dirty}}); j.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", name, j.Result, j.Reasons, tc.want)
		}
	}
}
