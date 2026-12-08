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

package g0b

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/labctl"
)

// counts reads the run count n times, counting a run after each read.
func counts(t *testing.T, d Deps, n int) []int {
	var got []int
	for range n {
		c, err := readRunCount(d)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, c.Count)
		if err := bumpRunCount(d); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

func TestRunsSinceRevertResetsOnSecondRevert(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	newBuild(t, d, true)
	t0 := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if got := counts(t, d, 2); got[0] != 0 || got[1] != 1 {
		t.Errorf("never reverted: %v, want [0 1]", got)
	}
	progress(t, d, labctl.OpRevert, labctl.ProgressComplete, t0)
	if got := counts(t, d, 2); got[0] != 0 || got[1] != 1 {
		t.Errorf("after a revert: %v, want [0 1]", got)
	}
	// The same base, generation and all, reverted again.
	progress(t, d, labctl.OpRevert, labctl.ProgressComplete, t0.Add(time.Hour))
	if got := counts(t, d, 1); got[0] != 0 {
		t.Errorf("after the second revert: %v, want [0]", got)
	}
}

func TestPreRunRecordsRevert(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	newBuild(t, d, true)
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir()}
	at, n, err := recordRevert(d, rc)
	if err != nil || at != nil || n != 0 {
		t.Fatalf("never reverted: %v, %d, %v", at, n, err)
	}
	t0 := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	progress(t, d, labctl.OpRevert, labctl.ProgressComplete, t0)
	counts(t, d, 1)
	at, n, err = recordRevert(d, rc)
	if err != nil || at == nil || !at.Equal(t0.Add(time.Minute)) || n != 1 {
		t.Fatalf("after a revert and a run: %v, %d, %v", at, n, err)
	}
	b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/before/runs-since-revert.json"))
	var c runCount
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.Count != 1 || !c.RevertStarted.Equal(t0) {
		t.Errorf("runs-since-revert.json: %s, %v", b, err)
	}
	rev, err := os.ReadFile(filepath.Join(rc.Dir, "lab/before/revert.json"))
	want, _ := os.ReadFile(buildFile(d, "revert.json"))
	if err != nil || string(rev) != string(want) {
		t.Errorf("lab/before/revert.json is not labctl's: %v", err)
	}
	if err := os.WriteFile(buildFile(d, "runs-since-revert"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recordRevert(d, rc); err == nil {
		t.Error("a damaged runs-since-revert was read")
	}
}
