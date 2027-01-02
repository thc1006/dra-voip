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

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// pathRuns writes the OUT directories of attempts 1 to 3 of a formal series
// of NG15's dtls, all PASS, after edit has changed attempt at.
func pathRuns(t *testing.T, at int, edit func(dir string, r *runjson.Run)) []string {
	t.Helper()
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for n := 1; n <= 3; n++ {
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r.CaseID, r.Variant, r.Attempt = "NG15", "dtls", n
		dir := t.TempDir()
		files := map[string]string{"commit": string(r.Commits.Test) + "\n"}
		for _, node := range []string{"cp", "worker-a", "worker-b"} {
			files["images-"+node+".txt"] = "voip-relay sha256:1\n"
		}
		for i, f := range r.Files {
			files[filepath.Join("call", string(f.Path))] = string(f.ID)
			r.Files[i].SHA256, r.Files[i].Bytes = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(f.ID)))), int64(len(f.ID))
		}
		for name, body := range files {
			writeIn(t, dir, name, body)
		}
		if n == at {
			edit(dir, &r)
		}
		if err := g0a.WriteRunJSON(filepath.Join(dir, "call"), r); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

func writeIn(t *testing.T, dir, name, body string) {
	t.Helper()
	name = filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The verdict of a case that has a variant of g2path.sh says that it does
// not cover that one.
func TestAuditWithout(t *testing.T) {
	t.Cleanup(func() { delete(pathVariants, "NG04") })
	pathVariants["NG04"] = "dtls"
	dirs := labM17(t, 2, "formal", oneHead, hold, hold)
	checks := labM17(t, 2, "check", oneHead, hold, hold)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{append([]string{"audit-series", "-series=2", "M17"}, dirs...),
			"M17 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\nNG04 series 2 without dtls, which audit-path reads: PASS [\"PASS\" \"PASS\" \"PASS\"]\n"},
		{[]string{"audit-check", "-commit=" + oneHead[0], "-series=2", "M17", checks[0]},
			"M17 series 2 attempt 1: PASS []\nNG04 series 2 attempt 1 without dtls, which audit-path reads: PASS []\n"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), tc.args, &stdout, &stderr); code != 0 || stdout.String() != tc.want {
			t.Errorf("%s: exit %d, %q, %q; want 0 and %q", tc.args[0], code, stdout.String(), stderr.String(), tc.want)
		}
	}
}

func TestOfThree(t *testing.T) {
	for _, tc := range []struct {
		v    []runjson.VerdictValue
		want runjson.VerdictValue
	}{
		{[]runjson.VerdictValue{"FAIL", "FAIL", "FAIL"}, "FAIL"},
		{[]runjson.VerdictValue{"PASS", "FAIL", "BLOCKED"}, "BLOCKED"},
		{[]runjson.VerdictValue{"BLOCKED", "INVALID", "PASS"}, "INVALID"},
	} {
		if got := ofThree(tc.v); got != tc.want {
			t.Errorf("%q: %s, want %s", tc.v, got, tc.want)
		}
	}
}

func TestAuditPath(t *testing.T) {
	other := strings.Repeat("d", 64)
	fail := func(_ string, r *runjson.Run) {
		r.Verdict = &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: []runjson.Reason{"content/x: y"}}
		r.Judgments[0].Result, r.Judgments[0].Reasons = "fail", r.Verdict.Reasons
	}
	noCall := func(_ string, r *runjson.Run) {
		r.OracleSHA256, r.Directions, r.Captures, r.CaptureHealth, r.UAs, r.Relays = "", nil, nil, nil, nil, nil
		r.Resolved, r.Events, r.NGRequests, r.Injections, r.Judgments, r.Kamailio = runjson.Resolved{}, runjson.Events{}, nil, nil, nil, nil
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"precondition/x: y"}}
	}
	for name, tc := range map[string]struct {
		edit func(dir string, r *runjson.Run)
		want string // of stdout, or of stderr when no verdict is printed
		at   int    // the attempt that edit changes, 2 unless set
	}{
		"three PASS": {edit: func(string, *runjson.Run) {}, want: `NG15 dtls series 1: PASS ["PASS" "PASS" "PASS"]` + "\n"},
		"an INVALID": {edit: func(_ string, r *runjson.Run) {
			r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"precondition/x: y"}}
		}, want: `NG15 dtls series 1: INVALID ["PASS" "INVALID" "PASS"]` + "\n  attempt 2: INVALID [\"precondition/x: y\"]\n"},
		"no call in attempt 1": {edit: noCall, want: `NG15 dtls series 1: INVALID ["INVALID" "PASS" "PASS"]` + "\n  attempt 1: INVALID [\"precondition/x: y\"]\n", at: 1},
		"no call in attempt 2": {edit: noCall, want: `NG15 dtls series 1: INVALID ["PASS" "INVALID" "PASS"]` + "\n  attempt 2: INVALID [\"precondition/x: y\"]\n"},
		"a FAIL":               {edit: fail, want: `NG15 dtls series 1: FLAKY ["PASS" "FAIL" "PASS"]` + "\n  attempt 2: FAIL [\"content/x: y\"]\n"},
		"a FAIL on a stage of another commit": {edit: func(dir string, r *runjson.Run) {
			fail(dir, r)
			writeIn(t, dir, "commit", other)
		}, want: `NG15 dtls series 1: FLAKY ["PASS" "FAIL" "PASS"]` + "\n  attempt 2: FAIL [\"content/x: y\"]\n"},
		"a BLOCKED": {edit: func(dir string, r *runjson.Run) {
			noCall(dir, r)
			for i := range r.Clocks.Probes {
				r.Clocks.Probes[i].LastReadingAt, r.Clocks.Probes[i].MaxEpsilonMs = nil, nil
			}
			r.Verdict.Value, r.NotStarted = "BLOCKED", r.Verdict.Reasons
		}, want: `NG15 dtls series 1: BLOCKED ["PASS" "BLOCKED" "PASS"]` + "\n  attempt 2: BLOCKED [\"precondition/x: y\"]\n"},
		"another plan":    {edit: func(_ string, r *runjson.Run) { r.PlanSHA256 = runjson.SHA256(other) }, want: "plan:" + other},
		"another oracle":  {edit: func(_ string, r *runjson.Run) { r.OracleSHA256 = runjson.SHA256(other) }, want: "oracle:" + other},
		"another variant": {edit: func(_ string, r *runjson.Run) { r.Variant = "late" }, want: "variant:late"},
		"another commit": {edit: func(dir string, r *runjson.Run) {
			r.Commits.Test = runjson.Commit(other)
			writeIn(t, dir, "commit", other)
		}, want: "commit:" + other},
		"other images":     {edit: func(dir string, _ *runjson.Run) { writeIn(t, dir, "images-worker-b.txt", "x") }, want: "images:"},
		"a stage's commit": {edit: func(dir string, _ *runjson.Run) { writeIn(t, dir, "commit", other) }, want: "path-stage-commit is void"},
		"a diagnostic run": {edit: func(_ string, r *runjson.Run) {
			r.Role, r.Series, r.Diagnoses = "diagnostic", 2, 1
		}, want: `attempt 2 of role "diagnostic"`},
		"an attempt twice":      {edit: func(_ string, r *runjson.Run) { r.Attempt = 1 }, want: "the run is attempt 1"},
		"a file that changed":   {edit: func(dir string, r *runjson.Run) { writeIn(t, dir, "call/"+string(r.Files[0].Path), "x") }, want: "but run.json lists"},
		"without an image list": {edit: func(dir string, _ *runjson.Run) { _ = os.Remove(filepath.Join(dir, "images-cp.txt")) }, want: "images-cp.txt: no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"audit-path"}, pathRuns(t, cmp.Or(tc.at, 2), tc.edit)...), &stdout, &stderr)
			if strings.HasPrefix(tc.want, "NG15") {
				if stdout.String() != tc.want || (code == 0) != (name == "three PASS") {
					t.Errorf("exit %d, %q, %q; want %q", code, stdout.String(), stderr.String(), tc.want)
				}
			} else if code != 1 || stdout.Len() > 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d, %q, %q; want 1 and %q", code, stdout.String(), stderr.String(), tc.want)
			}
		})
	}
}
