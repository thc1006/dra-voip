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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

var identity = []string{"epoch e1 1", "taints dra.voip/state=Starting", "relay 100 5", "rtpengine 101 6", "gate 77"}

// replacement is a call of 60 s with the replacement 20 s in, and no
// packet lost.
func replacement() Replacement {
	start := time.Unix(1000, 0)
	dir := func(from, to string) runjson.Direction {
		return runjson.Direction{From: runjson.Name(from), To: runjson.Name(to),
			Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}}
	}
	r := Replacement{Marks: map[string]time.Time{"node-delete": start.Add(20 * time.Second), "node-ready": start.Add(30 * time.Second)},
		Before: identity, After: identity, Kept: true}
	r.Call.Start, r.Call.End = start, start.Add(60*time.Second)
	r.Call.Directions = []runjson.Direction{dir("ua-a", "ua-b"), dir("ua-b", "ua-a")}
	return r
}

func TestD08Precondition(t *testing.T) {
	late := replacement()
	late.Marks["node-ready"] = late.Call.End.Add(time.Second)
	missing := replacement()
	delete(missing.Marks, "node-delete")
	for name, tt := range map[string]struct {
		r    Replacement
		want runjson.JudgmentResult
	}{"during the call": {replacement(), "holds"}, "ready after the call": {late, "void"}, "no delete": {missing, "void"}} {
		if got := D08Precondition(tt.r); got.Result != tt.want {
			t.Errorf("%s: D08Precondition() = %s %q, want %s", name, got.Result, got.Reasons, tt.want)
		}
	}
}

func TestStateRetained(t *testing.T) {
	changed := replacement()
	changed.After = append([]string{}, identity...)
	changed.After[3] = "rtpengine 202 9"
	noGate := replacement()
	noGate.Before, noGate.After = identity[:4], identity[:4]
	for name, tt := range map[string]struct {
		r    Replacement
		want runjson.JudgmentResult
	}{"same": {replacement(), "holds"}, "new rtpengine": {changed, "fail"}, "no gate": {noGate, "void"}} {
		if got := StateRetained(tt.r); got.Result != tt.want {
			t.Errorf("%s: StateRetained() = %s %q, want %s", name, got.Result, got.Reasons, tt.want)
		}
	}
}

func TestMediaUnaffected(t *testing.T) {
	lost := replacement()
	lost.Call.Directions[1].Loss.EndToEnd.Lost = 12
	silent := replacement()
	silent.Call.Directions[0].Loss.EndToEnd = runjson.LossResult{Unestimable: "no packets"}
	for name, tt := range map[string]struct {
		r    Replacement
		want runjson.JudgmentResult
	}{"no loss": {replacement(), "holds"}, "lost": {lost, "fail"}, "no estimate": {silent, "void"}} {
		if got := MediaUnaffected(tt.r); got.Result != tt.want {
			t.Errorf("%s: MediaUnaffected() = %s %q, want %s", name, got.Result, got.Reasons, tt.want)
		}
	}
}

func TestBlockKept(t *testing.T) {
	lost := replacement()
	lost.Kept = false
	conflict := replacement()
	conflict.Conflicts = 1
	for name, tt := range map[string]struct {
		r    Replacement
		want runjson.JudgmentResult
	}{"kept": {replacement(), "holds"}, "not taken": {lost, "fail"}, "conflict": {conflict, "fail"}} {
		if got := BlockKept(tt.r); got.Result != tt.want {
			t.Errorf("%s: BlockKept() = %s %q, want %s", name, got.Result, got.Reasons, tt.want)
		}
	}
}

func TestMarks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "marks.tsv")
	if err := os.WriteFile(file, []byte("node-delete\t1000.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := marks(file)
	if err != nil || !m["node-delete"].Equal(time.Unix(1000, 5e8)) {
		t.Errorf("marks() = %v, %v, want node-delete at 1000.5 s", m, err)
	}
	if err := os.WriteFile(file, []byte("node-delete 1000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := marks(file); err == nil {
		t.Error("marks() of a line without a tab gave no error")
	}
}
