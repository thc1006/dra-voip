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

package runjson

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

// minimal returns the G0a smoke fixture, a run of M01.
func minimal(t *testing.T) Run { t.Helper(); return fixture(t, "g0a-smoke") }

func mustValid(t *testing.T, r Run) {
	t.Helper()
	if err := r.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

// wantErr fails unless err has a line that starts with path and holds want.
func wantErr(t *testing.T, err error, path, want string) {
	t.Helper()
	if err != nil {
		for line := range strings.SplitSeq(err.Error(), "\n") {
			if strings.HasPrefix(line, path+": ") && strings.Contains(line, want) {
				return
			}
		}
	}
	t.Errorf("err = %v; want %s: ...%s...", err, path, want)
}

// change edits a fixture. The result must fail at path with want, or be
// valid if path is empty.
type change struct {
	name       string
	mod        func(r *Run)
	path, want string
}

func checkChanges(t *testing.T, base string, cases []change) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := fixture(t, base)
			tc.mod(&r)
			if tc.path == "" {
				mustValid(t, r)
			} else {
				wantErr(t, r.Validate(), tc.path, tc.want)
			}
		})
	}
}

func TestSchemaVersion(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"0", func(r *Run) { r.SchemaVersion = 0 }, "schemaVersion", "want 1"},
		{"99", func(r *Run) { r.SchemaVersion = 99 }, "schemaVersion", "want 1"},
	})
}

func TestRunIDFormat(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"start 22 s later", func(r *Run) { r.Start = r.Start.Add(22 * time.Second) }, "", ""},
		{"start 15 min later", func(r *Run) { r.Start, r.End = r.Start.Add(15*time.Minute), r.End.Add(15*time.Minute) }, "", ""},
		{"start 1 s earlier", func(r *Run) { r.Start = r.Start.Add(-time.Second) }, "runID", "later than the start"},
		{"ID 1 s later", func(r *Run) { r.RunID = "20261204T143001Z-1a2b" }, "runID", "later than the start"},
		{"upper", func(r *Run) { r.RunID = "20261204T143000Z-1A2B" }, "runID", "match"},
		{"no Z", func(r *Run) { r.RunID = "20261204T143000-1a2b" }, "runID", "match"},
		{"empty", func(r *Run) { r.RunID = "" }, "runID", "required"},
	})
}

func TestEnums(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"environment", func(r *Run) { r.Environment = "g0a" }, "environment", "not one of"},
		{"purpose", func(r *Run) { r.Purpose = "test" }, "purpose", "not one of"},
	})
}

func TestPurposeEnvironment(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"formal in G0a", func(r *Run) { r.Purpose = "formal" }, "environment", "G0"},
		{"robustness in G0a", func(r *Run) { r.Purpose = "robustness" }, "environment", "g0b"},
		{"baseline in kind", func(r *Run) { r.Purpose, r.Environment = "baseline", "kind" }, "purpose", "G0"},
		{"calibration in lab", func(r *Run) { r.Purpose, r.Environment = "calibration", "lab" }, "purpose", "G0"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"robustness in G0b", func(r *Run) { r.Purpose = "robustness" }, "", ""},
	})
}

func TestAttempt(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"baseline 0", func(r *Run) { r.Purpose, r.Attempt = "baseline", 0 }, "attempt", "1 to 3"},
		{"baseline 4", func(r *Run) { r.Purpose, r.Attempt = "baseline", 4 }, "attempt", "1 to 3"},
		{"smoke 20", func(r *Run) { r.Attempt = 20 }, "", ""},
		{"smoke 0", func(r *Run) { r.Attempt = 0 }, "attempt", "at least 1"},
	})
}

func TestTimes(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"end before start", func(r *Run) { r.End = r.Start.Add(-time.Second) }, "end", "before start"},
		{"+08:00", func(r *Run) { r.Start = r.Start.In(time.FixedZone("", 8*3600)) }, "start", "UTC"},
		{"+00:00", func(r *Run) { r.Start = r.Start.In(time.FixedZone("", 0)) }, "start", "not +00:00"},
		{"zero", func(r *Run) { r.Start = time.Time{} }, "start", "required"},
	})
}

func TestFormats(t *testing.T) {
	hex := strings.Repeat
	for _, tc := range []struct {
		typ reflect.Type
		s   string
		ok  bool
	}{
		{reflect.TypeFor[SHA256](), hex("0a", 32), true},
		{reflect.TypeFor[SHA256](), hex("a", 63), false},
		{reflect.TypeFor[SHA256](), hex("A", 64), false},
		{reflect.TypeFor[Commit](), hex("b", 64), true},
		{reflect.TypeFor[Commit](), hex("b", 40), false},
		{reflect.TypeFor[UpstreamCommit](), "bd4a7189d83d94237b6f42f3b8274664dbe6ff94", true},
		{reflect.TypeFor[UpstreamCommit](), hex("c", 64), true},
		{reflect.TypeFor[UpstreamCommit](), hex("c", 41), false},
		{reflect.TypeFor[UpstreamCommit](), hex("C", 40), false},
		{reflect.TypeFor[ImageID](), "sha256:" + hex("d", 64), true},
		{reflect.TypeFor[ImageID](), hex("d", 64), false},
		{reflect.TypeFor[ID](), "ua-a.wav_1", true},
		{reflect.TypeFor[ID](), "-a", false},
		{reflect.TypeFor[ID](), "Ua", false},
		{reflect.TypeFor[ID](), "ua/a", false},
	} {
		if got := formats[tc.typ].MatchString(tc.s); got != tc.ok {
			t.Errorf("%s %q: match %v, want %v", tc.typ.Name(), tc.s, got, tc.ok)
		}
	}
}

func TestTimePattern(t *testing.T) {
	for s, ok := range map[string]bool{
		"2026-12-04T14:30:00Z": true, "2026-12-31T23:59:59.123456789Z": true, "2026-01-01T00:00:00.5Z": true,
		"2026-13-04T14:30:00Z": false, "2026-00-04T14:30:00Z": false, "2026-12-00T14:30:00Z": false,
		"2026-12-32T14:30:00Z": false, "2026-12-04T24:00:00Z": false, "2026-12-04T23:60:00Z": false,
		"2026-12-04T23:59:60Z": false, "2026-12-04T14:30:00.1234567891Z": false, "2026-12-04t14:30:00z": false,
	} {
		if got := timePattern.MatchString(s); got != ok {
			t.Errorf("%s: match %v, want %v", s, got, ok)
		}
	}
}

func TestErrorPaths(t *testing.T) {
	r := minimal(t)
	r.Environment, r.Attempt = "g0a", 0
	err := r.Validate()
	wantErr(t, err, "environment", "g0a")
	wantErr(t, err, "attempt", "is 0")
	if n := len(strings.Split(err.Error(), "\n")); n != 2 {
		t.Errorf("%d errors, want 2: %v", n, err)
	}
}

func TestReasonFormat(t *testing.T) {
	for s, ok := range map[string]bool{
		"precondition/bridge-netfilter: bridge-nf-call-iptables is 1": true,
		"maintenance/steal-time: 0.12 at 10:00:01":                    true,
		"foo/bar: x":                   false,
		"content/x:":                   false,
		"content/x: ":                  false,
		"declared-limit/Epsilon: x":    false,
		"bridge netfilter: x":          false,
		"precondition/-netfilter: x":   false,
		"execution/kernel-taint-added": false,
	} {
		if got := formats[reflect.TypeFor[Reason]()].MatchString(s); got != ok {
			t.Errorf("%q: match %v, want %v", s, got, ok)
		}
	}
}

func TestNotStartedReasons(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"bad", func(r *Run) { r.NotStarted = []Reason{"precondition/clocksource: tsc", "clocksource is tsc"} }, "notStarted[1]", "match"},
		{"two", func(r *Run) {
			r.NotStarted = []Reason{"precondition/clocksource: tsc", "declared-limit/chrony-convergence: waited 900 s"}
		}, "", ""},
	})
}

func TestVerdictEnum(t *testing.T) {
	checkChanges(t, "lab-formal", []change{
		{"OK", func(r *Run) { r.Verdict.Value = "OK" }, "verdict.value", "not one of"},
		{"FLAKY", func(r *Run) { r.Verdict.Value = "FLAKY" }, "verdict.value", "case-level"},
		{"PENDING", func(r *Run) { r.Verdict.Value = "PENDING" }, "verdict.value", "case-level"},
	})
}

func TestVerdictCause(t *testing.T) {
	reason := []Reason{"acceptance-limit/resource-slice: none within 30 s"}
	checkChanges(t, "lab-formal", []change{
		{"FAIL without cause", func(r *Run) { *r.Verdict = Verdict{Value: "FAIL", Reasons: reason} }, "verdict.cause", "required"},
		{"INVALID without cause", func(r *Run) { *r.Verdict = Verdict{Value: "INVALID", Reasons: reason} }, "verdict.cause", "required"},
		{"BLOCKED project", func(r *Run) { *r.Verdict = Verdict{"BLOCKED", "project", reason} }, "verdict.cause", "environment"},
		{"PASS with cause", func(r *Run) { r.Verdict.Cause = "unknown" }, "verdict.cause", "PASS"},
		{"FAIL without reason", func(r *Run) { *r.Verdict = Verdict{Value: "FAIL", Cause: "unknown"} }, "verdict.reasons", "at least one"},
		{"BLOCKED without reason", func(r *Run) { *r.Verdict = Verdict{Value: "BLOCKED", Cause: "environment"} }, "verdict.reasons", "at least one"},
		{"INVALID without reason", func(r *Run) { *r.Verdict = Verdict{Value: "INVALID", Cause: "unknown"} }, "verdict.reasons", "at least one"},
		{"FAIL unknown", func(r *Run) { *r.Verdict = Verdict{"FAIL", "unknown", reason} }, "", ""},
		{"INVALID environment", func(r *Run) { *r.Verdict = Verdict{"INVALID", "environment", reason} }, "", ""},
		{"FAIL environment", func(r *Run) { *r.Verdict = Verdict{"FAIL", "environment", reason} }, "verdict.cause", "recorded as INVALID"},
	})
}

func TestFailCausedByEnvironment(t *testing.T) {
	r := Run{Purpose: "formal", Verdict: &Verdict{"FAIL", "environment", []Reason{"content/sdp: relay-2 is in the SDP"}}}
	wantErr(t, r.Validate(), "verdict.cause", "recorded as INVALID")
}

func TestOneResultBlock(t *testing.T) {
	checkChanges(t, "lab-formal", []change{
		{"formal without verdict", func(r *Run) { r.Verdict = nil }, "verdict", "required"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"smoke with verdict", func(r *Run) { r.Verdict = &Verdict{Value: "PASS"} }, "verdict", "only"},
		{"calibration with outcome", func(r *Run) {
			r.Purpose, r.Outcome = "calibration", &Outcome{Declared: "pass", Holds: true}
		}, "outcome", "only"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"baseline without outcome", func(r *Run) { r.Outcome = nil }, "outcome", "required"},
		{"baseline with smoke", func(r *Run) { r.Smoke = []SmokeCheck{{Name: "run", OK: true}} }, "smoke", "only"},
	})
}

func TestOutcome(t *testing.T) {
	stop := Reason("observation-requirement/injection-not-observed: relay-1 never exited")
	other := Reason("observation-requirement/probe-coverage: probes stopped early")
	checkChanges(t, "g0b-t3-no-stop", []change{
		{"declared reason missing", func(r *Run) { r.Outcome.Reasons = []Reason{other} }, "outcome.declaredReasons[0]", "not among"},
		{"declared reason present", func(r *Run) { r.Outcome.Reasons = []Reason{other, stop} }, "", ""},
		{"void without declared reasons", func(r *Run) {
			*r.Outcome = Outcome{Declared: "void", Reasons: []Reason{stop}, Holds: true}
		}, "outcome.declaredReasons", "required"},
		{"notCounted and holds", func(r *Run) { r.Outcome.NotCounted = []Reason{other} }, "outcome.holds", "notCounted"},
		{"not holding without reasons", func(r *Run) { r.Outcome.Holds, r.Outcome.Reasons = false, nil }, "outcome.reasons", "at least one"},
		{"not holding", func(r *Run) { r.Outcome.Holds, r.Outcome.Reasons = false, []Reason{other} }, "", ""},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"declared reasons on negative", func(r *Run) { r.Outcome.DeclaredReasons = []Reason{other} }, "outcome.declaredReasons", "only"},
	})
}

// toCalibration turns the smoke fixture into a valid calibration run.
func toCalibration(r *Run) {
	r.Purpose, r.Smoke, r.Calibration = "calibration", nil, &Calibration{Included: true}
}

func TestCalibration(t *testing.T) {
	excluded := Reason("content/leak: tone of ua-a heard at ua-c")
	checkChanges(t, "g0a-smoke", []change{
		{"included", toCalibration, "", ""},
		{"excluded", func(r *Run) { toCalibration(r); *r.Calibration = Calibration{false, excluded} }, "", ""},
		{"excluded without reason", func(r *Run) { toCalibration(r); r.Calibration.Included = false }, "calibration.excludedReason", "required"},
		{"included with reason", func(r *Run) { toCalibration(r); r.Calibration.ExcludedReason = excluded }, "calibration.excludedReason", "included"},
		{"without calibration", func(r *Run) { toCalibration(r); r.Calibration = nil }, "calibration", "required"},
	})
}

func TestSmokeRunFirst(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"not run", func(r *Run) { r.Smoke[0].Name = "pjsua exit" }, "smoke[0].name", "run"},
		{"empty", func(r *Run) { r.Smoke = []SmokeCheck{} }, "smoke", "required"},
	})
}

func TestSmokeNoPass(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"verdict", func(r *Run) { r.Verdict = &Verdict{Value: "PASS"} }, "verdict", "only"},
		{"failed without error", func(r *Run) { r.Smoke[0].OK = false }, "smoke[0].error", "required"},
		{"same name twice", func(r *Run) { r.Smoke = append(r.Smoke, r.Smoke[1]) }, "smoke[2].name", "twice"},
	})
	data := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte(`"ok": true,`), nil, 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "smoke[0].ok: missing") {
		t.Errorf("without ok: err = %v", err)
	}
}

func TestNotStartedByPurpose(t *testing.T) {
	ns := []Reason{"precondition/bridge-netfilter: bridge-nf-call-iptables is 1"}
	checkChanges(t, "kind-formal", []change{
		{"formal FAIL", func(r *Run) { r.NotStarted = ns }, "verdict.value", "BLOCKED"},
		{"formal BLOCKED", func(r *Run) { r.NotStarted, *r.Verdict = ns, Verdict{"BLOCKED", "environment", ns} }, "", ""},
		{"formal BLOCKED without the reason", func(r *Run) {
			r.NotStarted, *r.Verdict = ns, Verdict{"BLOCKED", "environment", []Reason{"precondition/clocksource: tsc"}}
		}, "verdict.reasons", string(ns[0])},
		{"formal BLOCKED with the reason reworded", func(r *Run) {
			r.NotStarted, *r.Verdict = ns, Verdict{"BLOCKED", "environment", []Reason{"precondition/bridge-netfilter: was 1"}}
		}, "verdict.reasons", string(ns[0])},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"baseline holds", func(r *Run) { r.NotStarted = ns }, "outcome.holds", "notStarted"},
		{"baseline notCounted", func(r *Run) {
			r.NotStarted, r.Outcome.Holds, r.Outcome.Reasons = ns, false, ns
		}, "outcome.notCounted", "notStarted"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"calibration included", func(r *Run) { toCalibration(r); r.NotStarted = ns }, "calibration.included", "notStarted"},
	})
}
