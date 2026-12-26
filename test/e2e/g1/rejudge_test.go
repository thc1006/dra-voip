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
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// savedShared saves a watch-negative run that saw s as the driver does,
// with change made to the input before it is saved, and returns its
// directory.
func savedShared(t *testing.T, s Shared, change func(*Shared)) string {
	t.Helper()
	s, content := sharedRun(t, s)
	dir, r := t.TempDir(), VariantRun{Observations: []Observation{NoSecondPrepare(s), Quarantine(s)}}
	for path, c := range content {
		if err := r.Save(dir, "x", "harness-log", path, []byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	r.Judge()
	f := &runFiles{dir: dir}
	in := sharedInput(f)
	change(&in)
	b, err := EncodeJudged(in)
	if err := errors.Join(f.err, err, r.Save(dir, "judged-shared", "timeline", "judged/shared.json", b)); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestRejudgeInput changes a saved input before run.json lists it, so that
// only the run's other files can show it. An observation that fails on the
// changed input is a fail, and any other is void.
func TestRejudgeInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Shared)
		differ string
		now    [2]string
	}{
		{"as written", func(*Shared) {}, "", [2]string{}},
		{"a version of the claim gone", func(s *Shared) { s.Claims = s.Claims[1:] }, "Claims", [2]string{"void", "void"}},
		{"an event of the record gone", func(s *Shared) { s.Record = s.Record[:len(s.Record)-1] }, "Record", [2]string{"void", "fail"}},
		{"two versions of the claim swapped", func(s *Shared) { s.Claims[0], s.Claims[1] = s.Claims[1], s.Claims[0] }, "Claims", [2]string{"void", "void"}},
		{"a slice in place of none", func(s *Shared) { s.Slices = append(s.Slices, s.Slices[0]) }, "Slices", [2]string{"void", "void"}},
		{"a watch that broke", func(s *Shared) { s.Whole = false }, "Whole", [2]string{"void", "void"}},
		{"another mark and end", func(s *Shared) { s.Mark, s.End = s.Record[0], s.End.Add(1) }, "End, Mark", [2]string{"fail", "void"}},
	} {
		var out strings.Builder
		same, err := Rejudge(&out, savedShared(t, quarantined(), tc.change))
		if tc.differ == "" {
			if err != nil || !same || strings.Count(out.String(), "recorded holds, the same now") != 2 {
				t.Errorf("%s: got %v, %v and %q, want the same", tc.name, same, err, out.String())
			}
			continue
		}
		if err != nil || same || !strings.Contains(out.String(), "k04-no-second-prepare recorded holds, now "+tc.now[0]+" ") ||
			!strings.Contains(out.String(), "k04-quarantine recorded holds, now "+tc.now[1]+" ") || strings.Count(out.String(), "differ in "+tc.differ+"\"") != 2 {
			t.Errorf("%s: got %v, %v and %q, want %v for %s", tc.name, same, err, out.String(), tc.now, tc.differ)
		}
	}
}

// TestRejudgeFail has a run in which the claim moved to another device. It
// fails also when the saved input lacks that, or alone has it.
func TestRejudgeFail(t *testing.T) {
	move := func(s *Shared) {
		cl := *s.Claims[0].DeepCopy()
		cl.Status.Allocation.Devices.Results[0].Device = "a9"
		s.Claims = append(s.Claims, cl)
	}
	moved := quarantined()
	move(&moved)
	for name, dir := range map[string]string{
		"not in the saved input":  savedShared(t, moved, func(s *Shared) { s.Claims = s.Claims[:len(s.Claims)-1] }),
		"only in the saved input": savedShared(t, quarantined(), move),
	} {
		var out strings.Builder
		same, err := Rejudge(&out, dir)
		line, _, _ := strings.Cut(out.String(), "\n")
		if err != nil || same || !strings.Contains(line, "now fail") || !strings.Contains(line, "worker/a9") || !strings.Contains(line, "differ in Claims") {
			t.Errorf("%s: got %v, %v and %q, want fail for a9 and the field", name, same, err, line)
		}
	}
}

// TestRejudgeVerdict changes run.json, which has no hash of its own.
func TestRejudgeVerdict(t *testing.T) {
	bad := quarantined()
	bad.Quarantines = nil
	pass := func(r *VariantRun) { r.Verdict = &runjson.Verdict{Value: "PASS"} }
	for _, tc := range []struct {
		name   string
		run    Shared
		change func(*VariantRun)
		want   []string
	}{
		{"a recorded fail that the files do not show", quarantined(), func(r *VariantRun) {
			r.Observations[1].Result, r.Observations[1].Reasons = "fail", []runjson.Reason{"content/k04-quarantine: x"}
			r.Judge()
		},
			[]string{"k04-quarantine recorded fail, now holds", "verdict recorded FAIL, now PASS"}},
		{"a fail not in run.json", bad, func(r *VariantRun) { r.Observations = r.Observations[:1]; pass(r) },
			[]string{"k04-quarantine not in run.json, now fail", "verdict recorded PASS, now FAIL"}},
		{"an observation that holds not in run.json", quarantined(), func(r *VariantRun) { r.Observations = r.Observations[:1] },
			[]string{"k04-quarantine not in run.json, now holds"}},
		{"another verdict than the fail beside it", bad, pass,
			[]string{"k04-quarantine recorded fail, the same now", "verdict recorded PASS, now FAIL"}},
	} {
		dir := savedShared(t, tc.run, func(*Shared) {})
		name := filepath.Join(dir, "run.json")
		b, err := os.ReadFile(name)
		var r VariantRun
		if err := errors.Join(err, json.Unmarshal(b, &r)); err != nil {
			t.Fatal(err)
		}
		tc.change(&r)
		if b, err = json.Marshal(r); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, b, 0o644); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		same, err := Rejudge(&out, dir)
		for _, line := range tc.want {
			if same || err != nil || !strings.Contains(out.String(), line) {
				t.Errorf("%s: got %v, %v and %q, want %q", tc.name, same, err, out.String(), line)
			}
		}
	}
}

// TestRejudgeFiles changes the files of a run that run.json lists.
func TestRejudgeFiles(t *testing.T) {
	for _, path := range []string{"judged/shared.json", "snapshots/2-shared.json", "watches/claims.json", "logs/dra-voip-node-worker.log", "end.json"} {
		for name, change := range map[string]func(file string) error{
			"changed": func(file string) error {
				b, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				b[len(b)/2]++ // The file keeps its size.
				return os.WriteFile(file, b, 0o644)
			},
			"gone":  os.Remove,
			"moved": func(file string) error { return os.Rename(file, file+"-1") },
		} {
			dir := savedShared(t, quarantined(), func(*Shared) {})
			if err := change(filepath.Join(dir, path)); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if same, err := Rejudge(&out, dir); same || err == nil || !strings.Contains(err.Error(), path) || out.String() != "" {
				t.Errorf("%s %s: got %v, %v and %q, want an error that names it", path, name, same, err, out.String())
			}
		}
	}
	dir := savedShared(t, quarantined(), func(*Shared) {})
	if err := os.WriteFile(filepath.Join(dir, "logs", "more.log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Rejudge(&strings.Builder{}, dir); err == nil || !strings.Contains(err.Error(), "does not list logs/more.log") {
		t.Errorf("a file not in run.json: got %v", err)
	}
}

// TestRejudgeOld judges a run from before judged/ was written.
func TestRejudgeOld(t *testing.T) {
	dir := t.TempDir()
	run := `{"files":[],"observations":[{"kind":"k01-ready","result":"holds"}]}`
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte(run), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if same, err := Rejudge(&out, dir); same || err != nil || !strings.Contains(out.String(), "k01-ready recorded holds, no saved input") {
		t.Errorf("got %v, %v and %q, want no saved input", same, err, out.String())
	}
}
