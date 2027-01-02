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
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const b01Asked = "2026-12-22T01:00:00.1Z"

// formalB01 has the runner run attempt n of series 1 of B01, with a driver
// that leaves the watches of a relay-3 asked for at b01Asked and expansion.json
// with accepted, and a judge that gives every run result. A void run has no
// images. It returns the evidence directory.
func formalB01(t *testing.T, n int, commit string, seed uint64, accepted string, result runjson.JudgmentResult) string {
	t.Helper()
	root := t.TempDir()
	const at = b01Asked
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(root, "driver.sh"): `#!/bin/sh
echo '` + at + ` {"type":"ADDED","object":{"metadata":{"name":"relay-3","uid":"r3","resourceVersion":"1"}}}' >"$1/relays-watch.json"
echo '` + at + ` {"type":"ADDED","object":{"metadata":{"name":"relay-3","uid":"p3","resourceVersion":"2"}}}' >"$1/pods-watch.json"
echo '` + at + ` {"type":"ADDED","object":{"metadata":{"name":"c","uid":"c","resourceVersion":"3"}}}' >"$1/claims-watch.json"
echo '{"accepted":"` + accepted + `"}' >"$1/expansion.json"
`,
		filepath.Join(root, "B01", "end-revert.txt"): "",
		filepath.Join(root, "B01", "end-check.txt"):  "ok a\n",
	})
	c := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == "B01" })].OnLab()
	c.Driver = "driver.sh"
	judge := g3.Judges["B01"]
	defer func() { g3.Judges["B01"] = judge }()
	g3.Judges["B01"] = func(string) ([]g1.Observation, error) {
		return []g1.Observation{{Kind: "test", Result: result}}, nil
	}
	a, err := newAttempt(c, nil, 1, n, "formal", "lab")
	if err != nil {
		t.Fatal(err)
	}
	look := func(ctx context.Context, r *g1.VariantRun, dir string) error {
		err := recordLab(ctx, r, dir)
		if result == "void" {
			r.Build.Images = nil
		}
		return err
	}
	rn := &g3.Runner{Root: root, Look: look, Head: commit}
	dir := filepath.Join(root, "B01")
	if _, err := rn.Run(t.Context(), c, a, seed, dir); err != nil {
		t.Fatal(err)
	}
	if err := g1.AppendSum(dir, "end-check.txt", []byte("ok a\n")); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestAuditPairs(t *testing.T) {
	// Seed 3 draws dra first and seed 6 baseline.
	void := formalB01(t, 1, "c0ffee", 3, "", "void")
	rerun := formalB01(t, 1, "c0ffee", 3, b01Asked, "holds")
	second := formalB01(t, 2, "c0ffee", 6, b01Asked, "holds")
	// One without the line of end-check.txt, and one without a format too.
	check := string(sumLine("end-check.txt", []byte("ok a\n")))
	cut, old := formalB01(t, 2, "c0ffee", 6, b01Asked, "holds"), formalB01(t, 2, "c0ffee", 6, b01Asked, "holds")
	rewrite(t, filepath.Join(cut, "B01"), check, "", "SHA256SUMS")
	rewrite(t, filepath.Join(old, "B01"), "\"format\": 1,\n  ", "", "series-1-attempt-2.json", "SHA256SUMS")
	rewrite(t, filepath.Join(old, "B01"), check, "", "SHA256SUMS")
	hash := regexp.MustCompile("`[^`]*`")
	rows := func(attempts, runs string) string {
		return "| Attempt | Seed | First variant | Summary SHA-256 | Verdict |\n|---|---|---|---|---|\n" + attempts +
			"\n| Attempt | Variant | Run ID | `` SHA-256 | Verdict |\n|---|---|---|---|---|\n" + runs
	}
	for _, tc := range []struct {
		name     string
		evidence []string
		code     int
		out, err string
	}{
		{"an attempt, its rerun and another", []string{void, rerun, second}, 0, rows(
			"| 1.1 | 3 | dra | `` | INVALID |\n| 1.1, rerun | 3 | dra | `` | PASS |\n| 1.2 | 6 | baseline | `` | PASS |\n",
			"| 1.1 | dra | `` | `` | INVALID |\n| 1.1 | baseline | `` | `` | INVALID |\n"+
				"| 1.1, rerun | dra | `` | `` | PASS |\n| 1.1, rerun | baseline | `` | `` | PASS |\n"+
				"| 1.2 | baseline | `` | `` | PASS |\n| 1.2 | dra | `` | `` | PASS |\n"), ""},
		{"one that is INVALID and was not run again", []string{void}, 1, rows("| 1.1 | 3 | dra | `` | INVALID |\n",
			"| 1.1 | dra | `` | `` | INVALID |\n| 1.1 | baseline | `` | `` | INVALID |\n"), ""},
		{"one that passed comes again", []string{rerun, rerun}, 1, "", "is no rerun of it"},
		{"a rerun with another seed", []string{void, formalB01(t, 1, "c0ffee", 6, b01Asked, "holds")}, 1, "", "is no rerun of it"},
		{"the same directory twice", []string{void, void, rerun}, 1, "", "in the evidence twice"},
		{"two reruns", []string{void, formalB01(t, 1, "c0ffee", 3, "", "void"), rerun}, 1, "", "only one rerun counts"},
		{"another commit", []string{rerun, formalB01(t, 2, "decade", 6, b01Asked, "holds")}, 1, "", "is of commit"},
		{"a first attempt of another commit", []string{formalB01(t, 1, "decade", 3, "", "void"), rerun}, 1, "", "is of commit"},
		{"times that the watches do not give", []string{formalB01(t, 1, "c0ffee", 3, "2026-12-22T01:00:00Z", "holds")}, 1, "", "expansion.json is not"},
		{"no end-check.txt in SHA256SUMS", []string{cut}, 1, "", "SHA256SUMS in"},
		{"nor a format", []string{old}, 0, rows("| 1.2 | 6 | baseline | `` | PASS |\n",
			"| 1.2 | baseline | `` | `` | PASS |\n| 1.2 | dra | `` | `` | PASS |\n"), "no line of end-check.txt"},
		{"no evidence", []string{t.TempDir()}, 1, "", "plan.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diag strings.Builder
			code := run(t.Context(), append([]string{"audit-pairs", "B01"}, tc.evidence...), &out, &diag)
			if got := hash.ReplaceAllString(out.String(), "``"); code != tc.code || got != tc.out || !strings.Contains(diag.String(), tc.err) {
				t.Errorf("exit status %d, %q and %q, want %d, %q and %q", code, got, diag.String(), tc.code, tc.out, tc.err)
			}
		})
	}

	var out strings.Builder
	run(t.Context(), []string{"audit-pairs", "B01", second}, &out, t.Output())
	for _, name := range []string{"series-1-attempt-2.json", "dra/run.json"} {
		b, err := os.ReadFile(filepath.Join(second, "B01", name))
		if want := fmt.Sprintf("`%x`", sha256.Sum256(b)); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("audit-pairs prints %s, %v, want %s of %s", out.String(), err, want, name)
		}
	}
}
