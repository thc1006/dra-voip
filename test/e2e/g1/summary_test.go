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
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const testPlan = runjson.SHA256("9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")

var testAttempt = Attempt{CaseID: "K04", Series: 1, PlanSHA256: testPlan, Attempt: 2, Variants: []string{"main", "two-containers"},
	Role: "formal", Purpose: "formal", Environment: "kind"}

// run is a run of testAttempt; at is its time, which orders run IDs.
func run(variant, at string, v runjson.VerdictValue, reruns ...runjson.Rerun) Run {
	id := runjson.RunID("20261208T" + at + "Z-0a1b")
	return ranOn(Run{SchemaVersion: new(runSchema), CaseID: "K04", Variant: variant, RunID: id, Attempt: 2, Series: 1, PlanSHA256: testPlan,
		Role: "formal", Purpose: "formal", Environment: "kind", Verdict: &runjson.Verdict{Value: v}, Reruns: reruns})
}

// ranOn sets in r what a run on a cluster of two workers records.
func ranOn(r Run) Run {
	r.Build.Images = []runjson.Image{{Name: "dra-voip-node"}, {Name: "voip-controller"}}
	r.DRAVoIP.WitnessSource = map[string][]string{"dra-voip-node": {"none"}, "voip-controller": {"none"}}
	r.Cluster = json.RawMessage(`{"nodeImage":{"imageID":"76c6"},"nodes":[{"name":"e2e-control-plane"},{"name":"e2e-worker"},{"name":"e2e-worker2"}]}`)
	r.CDI.Containerd = map[string]string{"e2e-worker": "v1.1.0", "e2e-worker2": "v1.1.0"}
	r.DRAVoIP.SelfChecks = []SelfCheck{{Node: "e2e-worker"}, {Node: "e2e-worker2"}}
	return r
}

func TestComposeUnrecorded(t *testing.T) {
	// lab sets the nodes of a lab cluster, whose control plane is not
	// named as kind's.
	lab := func(r *Run) {
		r.Cluster = json.RawMessage(`{"nodeImage":{"notApplicable":"kubeadm on the lab VMs"},"nodes":[{"name":"cp","controlPlane":true},{"name":"worker-a","controlPlane":false},{"name":"worker-b","controlPlane":false}]}`)
		r.CDI.Containerd = map[string]string{"worker-a": "v1.1.0", "worker-b": "v1.1.0"}
		r.DRAVoIP.SelfChecks = []SelfCheck{{Node: "worker-a"}, {Node: "worker-b"}}
	}
	for _, tc := range []struct {
		name string
		edit func(*Run)
		want runjson.VerdictValue
	}{
		{"all recorded", func(*Run) {}, "PASS"},
		{"version 0 records nothing", func(r *Run) { r.SchemaVersion, r.Cluster, r.Build.Images = new(0), nil, nil }, "PASS"},
		{"no node image", func(r *Run) { r.Build.Images = r.Build.Images[1:] }, "INVALID"},
		{"no controller witness source", func(r *Run) { delete(r.DRAVoIP.WitnessSource, "voip-controller") }, "INVALID"},
		{"no cluster", func(r *Run) { r.Cluster = nil }, "INVALID"},
		{"a cluster without its node image", func(r *Run) {
			r.Cluster = json.RawMessage(strings.Replace(string(r.Cluster), `"nodeImage":{"imageID":"76c6"},`, "", 1))
		}, "INVALID"},
		{"no containerd of a worker", func(r *Run) { delete(r.CDI.Containerd, "e2e-worker2") }, "INVALID"},
		{"no self-check of a worker", func(r *Run) { r.DRAVoIP.SelfChecks = r.DRAVoIP.SelfChecks[:1] }, "INVALID"},
		{"lab, all recorded", lab, "PASS"},
		{"lab, no containerd of worker-b", func(r *Run) { lab(r); delete(r.CDI.Containerd, "worker-b") }, "INVALID"},
		{"lab, no reason for no node image", func(r *Run) {
			lab(r)
			r.Cluster = json.RawMessage(strings.Replace(string(r.Cluster), `"notApplicable":"kubeadm on the lab VMs"`, "", 1))
		}, "INVALID"},
	} {
		main := run("main", "100000", "PASS")
		tc.edit(&main)
		s := Compose(testAttempt, []Run{main, run("two-containers", "100100", "PASS")})
		if s.Verdict != tc.want || tc.want == "INVALID" && !slices.Equal(items(s.Reasons), []string{"unrecorded"}) {
			t.Errorf("%s: Compose = %s %q, want %s", tc.name, s.Verdict, s.Reasons, tc.want)
		}
	}
}

func TestComposeMissing(t *testing.T) {
	cpu := []string{"20261208T100000Z-0a1b lacks the host's CPU model"}
	reset := func(r *Run, boots ...string) {
		r.CPUModel, r.Injections = "AMD EPYC 7763", []runjson.Injection{{Kind: "vm-reset", Host: "worker-a"}}
		if len(boots) == 2 {
			r.BootIDs = map[string][2]string{"worker-a": {boots[0], boots[1]}}
		}
	}
	boots := []string{"20261208T100000Z-0a1b lacks worker-a's boot IDs around the reset"}
	for _, tc := range []struct {
		name string
		edit func(*Run)
		want []string
	}{
		{"kind", func(r *Run) { r.CPUModel = "AMD EPYC 7763" }, nil},
		{"lab", func(r *Run) { r.Build.Platform = &runjson.Platform{CPUModel: "AMD EPYC 7763"} }, nil},
		{"neither", func(*Run) {}, cpu},
		{"a platform without it", func(r *Run) { r.Build.Platform = &runjson.Platform{QEMU: "10.0.2"} }, cpu},
		{"reset", func(r *Run) { reset(r, "b1", "b2") }, nil},
		{"reset without boot IDs", func(r *Run) { reset(r) }, boots},
		{"reset without the first", func(r *Run) { reset(r, "", "b2") }, boots},
		{"reset without the second", func(r *Run) { reset(r, "b1", "") }, boots},
		{"fault point", func(r *Run) {
			r.CPUModel, r.Injections = "AMD EPYC 7763", []runjson.Injection{{Kind: "fault-point", Host: "worker-a"}}
		}, nil},
		{"version 0", func(r *Run) { r.SchemaVersion = new(0) }, nil},
	} {
		a := testAttempt
		a.Variants = []string{"main"}
		r := run("main", "100000", "PASS")
		tc.edit(&r)
		if s := Compose(a, []Run{r}); s.Verdict != "PASS" || !slices.Equal(s.Missing, tc.want) {
			t.Errorf("%s: Compose = %s, missing %q, want PASS and %q", tc.name, s.Verdict, s.Missing, tc.want)
		}
	}
}

func replaces(at string, c runjson.RerunCategory) runjson.Rerun {
	return runjson.Rerun{RunID: runjson.RunID("20261208T" + at + "Z-0a1b"), Category: c, Reasons: []runjson.Reason{"precondition/test: void"}}
}

// items returns the item of each reason, the part between / and :.
func items(rs []runjson.Reason) []string {
	var out []string
	for _, r := range rs {
		_, after, _ := strings.Cut(string(r), "/")
		item, _, _ := strings.Cut(after, ":")
		out = append(out, item)
	}
	return out
}

func TestComposeAttempt(t *testing.T) {
	smoke := ranOn(Run{SchemaVersion: new(runSchema), CaseID: "K04", Variant: "main", RunID: "20261208T100000Z-0a1b", Attempt: 2, Series: 1, PlanSHA256: testPlan, Purpose: "smoke", Environment: "kind"})
	flaky := run("main", "100000", "FLAKY")
	for _, tc := range []struct {
		name  string
		runs  []Run
		want  runjson.VerdictValue
		items []string
	}{
		{"all pass", []Run{run("main", "100000", "PASS"), run("two-containers", "100100", "PASS")}, "PASS", nil},
		{"fail keeps the void", []Run{run("main", "100000", "FAIL"), run("two-containers", "100100", "INVALID")}, "FAIL", []string{"variant-fail", "variant-invalid"}},
		{"void then pass", []Run{
			run("main", "100000", "INVALID"), run("main", "100200", "PASS", replaces("100000", "void-or-invalid")),
			run("two-containers", "100100", "PASS"),
		}, "PASS", nil},
		{"void twice", []Run{
			run("main", "100000", "INVALID"), run("main", "100200", "INVALID", replaces("100000", "void-or-invalid")),
			run("two-containers", "100100", "PASS"),
		}, "INVALID", []string{"variant-invalid"}},
		{"blocked", []Run{run("main", "100000", "BLOCKED"), run("two-containers", "100100", "PASS")}, "BLOCKED", []string{"variant-blocked"}},
		{"fail is not run away", []Run{
			run("main", "100000", "FAIL"), run("main", "100200", "PASS", replaces("100000", "void-or-invalid")),
			run("two-containers", "100100", "PASS"),
		}, "FAIL", []string{"variant-fail"}},
		{"maintenance reruns are not counted", []Run{
			run("main", "100000", "INVALID"), run("main", "100200", "BLOCKED", replaces("100000", "void-or-invalid")),
			run("main", "100300", "PASS", replaces("100200", "maintenance")),
			run("two-containers", "100100", "PASS"),
		}, "PASS", nil},
		{"over the rerun limit", []Run{
			run("main", "100000", "INVALID"), run("main", "100200", "INVALID", replaces("100000", "void-or-invalid")),
			run("main", "100300", "PASS", replaces("100200", "environment")),
			run("two-containers", "100100", "PASS"),
		}, "INVALID", []string{"rerun-limit"}},
		{"missing variant", []Run{run("main", "100000", "PASS")}, "INVALID", []string{"missing-variant"}},
		{"missing variant under a fail", []Run{run("main", "100000", "FAIL")}, "FAIL", []string{"variant-fail", "missing-variant"}},
		{"missing rerun", []Run{
			run("main", "100200", "PASS", replaces("100000", "void-or-invalid")), run("two-containers", "100100", "PASS"),
		}, "INVALID", []string{"missing-rerun"}},
		{"not formal", []Run{smoke, run("two-containers", "100100", "PASS")}, "INVALID", []string{"spliced-run", "spliced-run"}},
		{"case verdict", []Run{flaky, run("two-containers", "100100", "PASS")}, "INVALID", []string{"spliced-run"}},
		{"replaced by each other", []Run{
			run("main", "100000", "PASS", replaces("100200", "void-or-invalid")), run("main", "100200", "PASS", replaces("100000", "void-or-invalid")),
			run("two-containers", "100100", "PASS"),
		}, "INVALID", []string{"rerun-limit", "missing-variant"}},
		{"splice over a fail", []Run{smoke, run("two-containers", "100100", "FAIL")}, "INVALID", []string{"spliced-run", "spliced-run", "variant-fail"}},
		{"duplicate variant", []Run{
			run("main", "100000", "PASS"), run("main", "100200", "PASS"), run("two-containers", "100100", "PASS"),
		}, "INVALID", []string{"duplicate-variant"}},
		{"unplanned variant", []Run{
			run("main", "100000", "PASS"), run("two-containers", "100100", "PASS"), run("extra", "100200", "PASS"),
		}, "INVALID", []string{"unplanned-variant"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Compose(testAttempt, tc.runs)
			if s.Verdict != tc.want || !slices.Equal(items(s.Reasons), tc.items) {
				t.Errorf("Compose = %s %q, want %s with items %q", s.Verdict, s.Reasons, tc.want, tc.items)
			}
		})
	}
}

func TestComposeListsEveryRun(t *testing.T) {
	first := run("main", "100000", "INVALID")
	first.Verdict.Cause, first.File, first.SHA256 = "unknown", "main-1/run.json", "5e1f"
	s := Compose(testAttempt, []Run{
		run("two-containers", "100100", "PASS"),
		run("main", "100200", "PASS", replaces("100000", "void-or-invalid")),
		first,
	})
	if s.CaseID != "K04" || s.Series != 1 || s.PlanSHA256 != testPlan || s.Attempt != 2 ||
		s.Role != "formal" || s.Purpose != "formal" || s.Environment != "kind" {
		t.Errorf("Compose names %s series %d plan %s attempt %d, role %s, purpose %s, environment %s",
			s.CaseID, s.Series, s.PlanSHA256, s.Attempt, s.Role, s.Purpose, s.Environment)
	}
	var got []string
	for _, v := range s.Variants {
		for _, r := range v.Runs {
			got = append(got, fmt.Sprintf("%s %s %s %s %s %s %d", v.Variant, r.RunID, r.Verdict, r.Cause, r.File, r.SHA256, len(r.Reruns)))
		}
	}
	want := []string{
		"main 20261208T100000Z-0a1b INVALID unknown main-1/run.json 5e1f 0",
		"main 20261208T100200Z-0a1b PASS    1",
		"two-containers 20261208T100100Z-0a1b PASS    0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Compose lists\n%q\nwant\n%q", got, want)
	}
}

func TestComposeRefusesOtherAttempts(t *testing.T) {
	// The other variant fails, so a run of another attempt shows it wins.
	for _, tc := range []struct {
		name  string
		edit  func(*Run)
		want  runjson.VerdictValue
		items []string
	}{
		{"other case", func(r *Run) { r.CaseID = "K01" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"other attempt", func(r *Run) { r.Attempt = 1 }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"other series", func(r *Run) { r.Series = 2 }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"other plan", func(r *Run) { r.PlanSHA256 = "60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"no series", func(r *Run) { r.Series = 0 }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"no plan", func(r *Run) { r.PlanSHA256 = "" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"check run", func(r *Run) { r.Role, r.Purpose = "", "check" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"diagnostic run", func(r *Run) { r.Role = "diagnostic" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"other environment", func(r *Run) { r.Environment = "lab" }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"runjson's schema", func(r *Run) { r.SchemaVersion = new(runjson.SchemaVersion) }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"no schema version", func(r *Run) { r.SchemaVersion = nil }, "INVALID", []string{"spliced-run", "variant-fail"}},
		{"same attempt", func(*Run) {}, "FAIL", []string{"variant-fail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main := run("main", "100000", "PASS")
			tc.edit(&main)
			s := Compose(testAttempt, []Run{main, run("two-containers", "100100", "FAIL")})
			if s.Verdict != tc.want || !slices.Equal(items(s.Reasons), tc.items) {
				t.Errorf("Compose = %s %q, want %s with items %q", s.Verdict, s.Reasons, tc.want, tc.items)
			}
		})
	}
}

func TestSummaryFailure(t *testing.T) {
	for _, tc := range []struct {
		runs []Run
		want string
	}{
		{[]Run{run("main", "100000", "PASS"), run("two-containers", "100100", "PASS")}, ""},
		{[]Run{run("main", "100000", "FAIL"), run("two-containers", "100100", "PASS")},
			`K04 series 1 attempt 2 is FAIL: ["execution/variant-fail: \"main\" run 20261208T100000Z-0a1b is FAIL"]`},
		{[]Run{run("main", "100000", "PASS")},
			`K04 series 1 attempt 2 is INVALID: ["execution/missing-variant: \"two-containers\" has no run"]`},
	} {
		s := Compose(testAttempt, tc.runs)
		got := ""
		if err := s.failure(); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("%s summary: failure() = %q, want %q", s.Verdict, got, tc.want)
		}
	}
}
