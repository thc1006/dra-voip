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
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// fakeSSH exits with $LAB_EXIT_STATUS for d11.sh, the first ssh of d11,
// and sends the files of $LAB_EXIT_RAW for the second, which exits with
// $LAB_EXIT_COPY.
const fakeSSH = `#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$#" -gt 0 ] || exit 2
shift
case $1 in
env) exit "$LAB_EXIT_STATUS" ;;
tar) tar -C "$LAB_EXIT_RAW" -cf - . && exit "$LAB_EXIT_COPY" ;;
*) exit 2 ;;
esac
`

// collected returns a directory with the files of d11.sh's OUT that every
// run needs.
func collected(t *testing.T) string {
	t.Helper()
	raw, files := t.TempDir(), ranOnFiles()
	for _, step := range []string{"before", "after"} {
		lab := labFiles()
		lab["qdiscs.txt"] = "qdisc noqueue 0: dev lab-media root refcnt 2\n"
		lab["nft-ruleset.txt"] = "table bridge dravoip_lab {\n}\n"
		for name, s := range lab {
			files[filepath.Join("lab", step, name)] = s
		}
	}
	for name, s := range files {
		p := filepath.Join(raw, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}

// TestLabCaseExit runs labCase in a child test with a fake ssh and wants
// the child to fail unless the attempt is PASS, after it wrote the summary
// and the variant's run.json. An empty file of the lab's or cluster's
// record, or a d11.sh or a copy of its files that failed, makes a PASS
// INVALID and leaves a FAIL.
func TestLabCaseExit(t *testing.T) {
	const stopped, copyFailed = "d11.sh stopped", "the copy failed"
	for _, tc := range []struct {
		mode  string
		empty string
		want  runjson.VerdictValue
	}{
		{"pass", "", "PASS"}, {"fail", "", "FAIL"}, {"invalid", "", "INVALID"}, {"blocked", "", "BLOCKED"},
		{"control", "", "PASS"}, {"missed-control", "", "INVALID"},
		{"fail", "lab/before/lab-commit.txt", "FAIL"}, {"fail", "cluster.json", "FAIL"},
		{"pass", "lab/before/lab-commit.txt", "INVALID"}, {"pass", "cluster.json", "INVALID"},
		{"control", "lab/before/lab-commit.txt", "INVALID"},
		{"pass", stopped, "INVALID"}, {"fail", stopped, "FAIL"}, {"control", stopped, "INVALID"},
		{"pass", copyFailed, "INVALID"}, {"fail", copyFailed, "FAIL"},
	} {
		t.Run(tc.mode+" "+tc.empty, func(t *testing.T) {
			dir := t.TempDir()
			raw := collected(t)
			status, copied, want, data := "0", "0", "execution/lab-record: ", ""
			name := tc.empty
			switch name {
			case copyFailed:
				copied, want = "2", `execution/lab-driver: d11.sh: ok, the copy of its files: exit status 2, the last step: "none"`
				name = ""
			case stopped:
				status, want = "1", `execution/lab-driver: d11.sh: exit status 1, the copy of its files: ok, the last step: "relay-r's Prepare again"`
				name, data = "steps.txt", "2026-12-25T04:10:31.201Z relay-r's Prepare again\nDomain 'worker-a' was reset\n\n"
			}
			if name != "" {
				if err := os.WriteFile(filepath.Join(raw, name), []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(dir, "bin")
			if err := errors.Join(os.Mkdir(bin, 0o755), os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSH), 0o755)); err != nil {
				t.Fatal(err)
			}
			evidence := filepath.Join(dir, "evidence")
			cmd := exec.Command(os.Args[0], "-test.run=^TestLabCaseExitChild$", "-test.count=1", "-test.timeout=30s",
				"-env=lab", "-purpose=check", "-stage=stage", "-seed=1", "-evidence="+evidence)
			cmd.Env = append(os.Environ(), "DRAVOIP_LAB_EXIT_CHILD="+tc.mode, "LAB_EXIT_RAW="+raw, "LAB_EXIT_STATUS="+status, "LAB_EXIT_COPY="+copied, "LAB_HOST=lab.invalid",
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
				t.Fatalf("%s: child did not run: %v", tc.mode, err)
			}
			var sum Summary
			var r VariantRun
			b, sumErr := os.ReadFile(filepath.Join(evidence, "D11-G1", "series-1-attempt-1.json"))
			if sumErr == nil {
				sumErr = json.Unmarshal(b, &sum)
			}
			b, runErr := os.ReadFile(filepath.Join(evidence, "D11-G1", "prepared", "run.json"))
			if runErr == nil {
				runErr = json.Unmarshal(b, &r)
			}
			if sumErr != nil || runErr != nil || sum.Verdict != tc.want || r.Verdict == nil || r.Verdict.Value != tc.want {
				t.Fatalf("%s: summary %s (%v), run %+v (%v); want both %s:\n%s", tc.mode, sum.Verdict, sumErr, r.Verdict, runErr, tc.want, out)
			}
			noted := slices.ContainsFunc(r.Verdict.Reasons, func(s runjson.Reason) bool { return strings.HasPrefix(string(s), want) })
			if noted != (tc.empty != "") {
				t.Errorf("%s with %q empty: reasons %q; want %q only for an incomplete run", tc.mode, tc.empty, r.Verdict.Reasons, want)
			}
			pass := tc.want == "PASS"
			failed := strings.Contains(string(out), "D11-G1 series 1 attempt 1 is "+string(tc.want))
			if (err == nil) != pass || failed == pass {
				t.Errorf("%s: child exit %v with the summary %s; want a failure that names it unless it is PASS:\n%s", tc.mode, err, tc.want, out)
			}
		})
	}
}

// TestLabCaseExitChild is TestLabCaseExit's child: labCase with a judge
// that gives the verdict DRAVOIP_LAB_EXIT_CHILD names.
func TestLabCaseExitChild(t *testing.T) {
	mode := os.Getenv("DRAVOIP_LAB_EXIT_CHILD")
	if mode == "" {
		t.Skip("run by TestLabCaseExit")
	}
	labCase(t, labSpec{caseID: "D11-G1", variants: []string{"prepared"}, judge: func(t *testing.T, r *VariantRun, _ string) []Observation {
		switch mode {
		case "pass":
			r.Observations = []Observation{NewObservation("lab-exit", nil, nil)}
		case "fail":
			r.Observations = []Observation{NewObservation("lab-exit", []string{"observed regression"}, nil)}
		case "invalid":
			r.Observations = []Observation{NewObservation("lab-exit", nil, []string{"missing observation"})}
		case "blocked":
			r.Verdict = &runjson.Verdict{Value: "BLOCKED", Reasons: []runjson.Reason{"environment-assumption/lab-exit: lab unavailable"}}
			return nil
		case "control", "missed-control":
			r.Observations = []Observation{NewObservation("d11-rebuild-before-register", []string{"registered before rebuild"}, nil)}
			r.JudgeRegisterEarly(mode == "control")
			return r.Observations
		default:
			t.Fatalf("unknown mode %q", mode)
		}
		r.Judge()
		return r.Observations
	}})
}
