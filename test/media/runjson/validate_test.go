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
	"crypto/sha256"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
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
		{"0", func(r *Run) { r.SchemaVersion = 0 }, "schemaVersion", "want 10"},
		{"99", func(r *Run) { r.SchemaVersion = 99 }, "schemaVersion", "want 10"},
	})
}

// shift moves every time in v by d.
func shift(v reflect.Value, d time.Duration) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			shift(v.Elem(), d)
		}
	case reflect.Slice:
		for i := range v.Len() {
			shift(v.Index(i), d)
		}
	case reflect.Struct:
		if t, ok := v.Interface().(time.Time); ok {
			v.Set(reflect.ValueOf(t.Add(d)))
			return
		}
		for i := range v.NumField() {
			shift(v.Field(i), d)
		}
	}
}

func TestRunIDFormat(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"ID 22 s earlier", func(r *Run) { r.RunID = "20261204T142938Z-1a2b" }, "", ""},
		{"start 15 min later", func(r *Run) { shift(reflect.ValueOf(r).Elem(), 15*time.Minute) }, "", ""},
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
		{"check in G0a", func(r *Run) { r.Purpose = "check" }, "environment", "g0b"},
		{"baseline in kind", func(r *Run) { r.Purpose, r.Environment = "baseline", "kind" }, "purpose", "G0"},
		{"calibration in lab", func(r *Run) { r.Purpose, r.Environment = "calibration", "lab" }, "purpose", "G0"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"robustness in G0b", func(r *Run) { r.Purpose = "robustness" }, "", ""},
		{"check in G0b", func(r *Run) { r.Purpose = "check" }, "", ""},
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
		// Both are written with Z, but read back as time.UTC.
		{"+00:00", func(r *Run) { r.Start = r.Start.In(time.FixedZone("", 0)) }, "start", "is in zone \"\", not time.UTC; call UTC()"},
		{"zone UTC", func(r *Run) { r.Start = r.Start.In(time.FixedZone("UTC", 0)) }, "start", "is in zone \"UTC\", not time.UTC; call UTC()"},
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
		{reflect.TypeFor[RunID](), "20261231T235959Z-0f0f", true},
		{reflect.TypeFor[RunID](), "20260099T996099Z-1a2b", false},
		{reflect.TypeFor[RunID](), "20261304T143000Z-1a2b", false},
		{reflect.TypeFor[SnapshotTime](), "20261201T000000Z", true},
		{reflect.TypeFor[SnapshotTime](), "99999999T999999Z", false},
		{reflect.TypeFor[SnapshotTime](), "20261201T000000", false},
		{reflect.TypeFor[SnapshotTime](), "20261201T240000Z", false},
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

// A plain string refuses each character of categories Cc, Cf, Zl and Zp;
// Text, such as a relay's argv, takes line feeds and tabs.
func TestControlCharacters(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"CR", func(r *Run) { r.Build.Tools.Tcpdump += "\r" }, "build.tools.tcpdump", "U+000D"},
		{"NUL", func(r *Run) { r.Build.Kernels[0].Release += "\x00" }, "build.kernels[0].release", "U+0000"},
		{"LF", func(r *Run) { r.Smoke[0].Detail += "\n" }, "smoke[0].detail", "U+000A"},
		{"tab", func(r *Run) { r.Smoke[1].Error += "\t" }, "smoke[1].error", "U+0009"},
		{"right-to-left override", func(r *Run) { r.Smoke[0].Detail = "\u202e" + r.Smoke[0].Detail }, "smoke[0].detail", "U+202E"},
		{"zero width space", func(r *Run) { r.Build.Tools.Go += "\u200b" }, "build.tools.go", "U+200B"},
		{"line separator", func(r *Run) { r.Build.Tools.Libpcap += "\u2028" }, "build.tools.libpcap", "U+2028"},
		{"paragraph separator", func(r *Run) { r.Build.Tools.Pjsua += "\u2029" }, "build.tools.pjsua", "U+2029"},
		{"key", func(r *Run) { r.Kamailio.Modparams["tm.fr_timer\r"] = "1" }, "kamailio.modparams", "U+000D"},
		{"stderr LF and tab", func(r *Run) { r.Captures[0].Stderr += "\tx\n" }, "", ""},
		{"stderr CR", func(r *Run) { r.Captures[0].Stderr += "\r\n" }, "captures[0].stderr", "U+000D"},
		{"relay argv LF and tab", func(r *Run) { r.Relays[0].Argv = append(r.Relays[0].Argv, "a\n\tb\n") }, "", ""},
		{"relay argv CR", func(r *Run) { r.Relays[0].Argv = append(r.Relays[0].Argv, "a\r\n") }, "relays[0].argv[4]", "U+000D"},
		{"relay argv right-to-left override", func(r *Run) { r.Relays[0].Argv[0] += "\u202e" }, "relays[0].argv[0]", "U+202E"},
		{"UA argv LF", func(r *Run) { r.UAs[0].Argv = append(r.UAs[0].Argv, "a\n") }, "uas[0].argv[5]", "U+000A"},
	})
}

func TestLine(t *testing.T) {
	in := " exit status 1\nbad\r\tline \u202e\n"
	if got, want := Line(in), "exit status 1; bad??line ?"; got != want {
		t.Errorf("Line(%q) = %q, want %q", in, got, want)
	}
}

func TestErrorPaths(t *testing.T) {
	r := minimal(t)
	r.RunID, r.Attempt = "run-1", 0
	err := r.Validate()
	wantErr(t, err, "runID", "run-1")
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
		// Go's \s and . differ from ECMA-262's on these.
		"content/x: \u00a0nbsp first": false,
		"content/x: \vvt first":       false,
		"content/x: \ufeffbom first":  false,
		"content/x: a\rb":             false,
		"content/x: a\u2028b":         false,
		"content/x: a\u2029b":         false,
		"content/x: a\u00a0b":         false,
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
			notStarted(r, "precondition/clocksource: tsc", "declared-limit/chrony-convergence: waited 900 s")
		}, "", ""},
		{"with directions", func(r *Run) { r.NotStarted = []Reason{"precondition/clocksource: tsc"} }, "directions", "notStarted"},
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
		{"BLOCKED project", func(r *Run) { *r.Verdict = Verdict{Value: "BLOCKED", Cause: "project", Reasons: reason} }, "verdict.cause", "environment"},
		{"PASS with cause", func(r *Run) { r.Verdict.Cause = "unknown" }, "verdict.cause", "PASS"},
		{"FAIL without reason", func(r *Run) { *r.Verdict = Verdict{Value: "FAIL", Cause: "unknown"} }, "verdict.reasons", "at least one"},
		{"BLOCKED without reason", func(r *Run) { *r.Verdict = Verdict{Value: "BLOCKED", Cause: "environment"} }, "verdict.reasons", "at least one"},
		{"INVALID without reason", func(r *Run) { *r.Verdict = Verdict{Value: "INVALID", Cause: "unknown"} }, "verdict.reasons", "at least one"},
		{"FAIL unknown", func(r *Run) {
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: reason}
			r.Judgments = nil
		}, "", ""},
		{"INVALID environment", func(r *Run) { *r.Verdict = Verdict{Value: "INVALID", Cause: "environment", Reasons: reason} }, "", ""},
		{"FAIL environment", func(r *Run) { *r.Verdict = Verdict{Value: "FAIL", Cause: "environment", Reasons: reason} }, "verdict.cause", "recorded as INVALID"},
	})
}

func TestFailCausedByEnvironment(t *testing.T) {
	r := Run{Purpose: "formal", Verdict: &Verdict{Value: "FAIL", Cause: "environment", Reasons: []Reason{"content/sdp: relay-2 is in the SDP"}}}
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
		{"declared reason present", func(r *Run) { r.Outcome.Reasons = append([]Reason{other, stop}, r.Outcome.Reasons...) }, "", ""},
		{"void without declared reasons", func(r *Run) {
			*r.Outcome = Outcome{Declared: "void", Reasons: []Reason{stop}, Holds: true}
		}, "outcome.declaredReasons", "required"},
		{"notCounted and holds", func(r *Run) { r.Outcome.NotCounted = []Reason{other} }, "outcome.holds", "notCounted"},
		{"not holding without reasons", func(r *Run) { r.Outcome.Holds, r.Outcome.Reasons = false, nil }, "outcome.reasons", "at least one"},
		{"not holding", func(r *Run) {
			r.Outcome.Holds, r.Outcome.Reasons = false, append([]Reason{other}, r.Outcome.Reasons...)
		}, "", ""},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"declared reasons on negative", func(r *Run) { r.Outcome.DeclaredReasons = []Reason{other} }, "outcome.declaredReasons", "only"},
	})
}

// toCalibration turns the smoke fixture into a valid calibration run.
func toCalibration(r *Run) {
	r.Purpose, r.Smoke, r.Calibration = "calibration", nil, &Calibration{Included: true}
	r.Seed = &Seed{Value: 7}
	if r.CaptureHealth == nil {
		for _, cp := range r.Captures {
			r.CaptureHealth = append(r.CaptureHealth, healthOf(cp))
		}
	}
	if r.G0aBridgeNetfilter == nil {
		r.G0aBridgeNetfilter = g0aState()
	}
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
		{"formal BLOCKED", func(r *Run) {
			r.NotStarted, *r.Verdict = ns, Verdict{Value: "BLOCKED", Cause: "environment", Reasons: ns}
		}, "", ""},
		{"formal BLOCKED without the reason", func(r *Run) {
			r.NotStarted, *r.Verdict = ns, Verdict{Value: "BLOCKED", Cause: "environment", Reasons: []Reason{"precondition/clocksource: tsc"}}
		}, "verdict.reasons", string(ns[0])},
		{"formal BLOCKED with the reason reworded", func(r *Run) {
			r.NotStarted, *r.Verdict = ns, Verdict{Value: "BLOCKED", Cause: "environment", Reasons: []Reason{"precondition/bridge-netfilter: was 1"}}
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

// noErrAt fails if err has a line at one of paths.
func noErrAt(t *testing.T, err error, paths ...string) {
	t.Helper()
	if err == nil {
		return
	}
	for line := range strings.SplitSeq(err.Error(), "\n") {
		for _, p := range paths {
			if strings.HasPrefix(line, p+": ") {
				t.Error(line)
			}
		}
	}
}

// orEmpty returns s, or one empty string if s is nil.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{""}
	}
	return s
}

func TestG0Items(t *testing.T) {
	g0 := []Environment{"g0a-podman", "g0a-docker", "g0b"}
	for _, it := range g0Items {
		if (it.declared != nil && it.declared[0] == "fail") != (it.checks != nil) {
			t.Errorf("%s %v: checks %v with declared %v", it.caseID, it.variants, it.checks, it.declared)
		}
		for _, v := range orEmpty(it.variants) {
			for _, env := range g0 {
				if it.envs != nil && !slices.Contains(it.envs, string(env)) || it.purpose == "robustness" && env != "g0b" {
					continue
				}
				for _, d := range orEmpty(it.declared) {
					base := "g0a-baseline"
					if env == "g0b" {
						base = "g0b-baseline"
					}
					r := fixture(t, base)
					r.Purpose, r.CaseID, r.Variant, r.Environment = it.purpose, it.caseID, Variant(v), env
					switch it.purpose {
					case "calibration":
						r.Outcome, r.Calibration = nil, &Calibration{Included: true}
					case "smoke":
						r.Outcome, r.Smoke = nil, []SmokeCheck{{Name: "run", OK: true}}
					default:
						reason := []Reason{"declared-limit/gap: 900 ms"}
						*r.Outcome = Outcome{Declared: Declared(d), DeclaredReasons: reason, Reasons: reason, Holds: true}
					}
					noErrAt(t, r.Validate(), "caseID", "variant", "environment", "outcome.declared")
				}
			}
		}
	}
	checkChanges(t, "g0a-baseline", []change{
		{"M20 without variant", func(r *Run) { r.Variant = "" }, "variant", "port-block"},
		{"selftest 4c", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "selftest", "4c", "fail" }, "variant", "4b"},
		{"T8 1s", func(r *Run) { r.CaseID, r.Variant = "T8", "1s" }, "variant", "400ms"},
		{"M01 with variant", func(r *Run) { r.CaseID, r.Variant = "M01", "port-block" }, "variant", "no variant"},
		{"T99", func(r *Run) { r.CaseID = "T99" }, "caseID", "G0"},
		{"N01 on docker", func(r *Run) {
			r.Environment, r.CaseID, r.Variant, r.Outcome.Declared = "g0a-docker", "N01", "preserve", "pass"
		}, "environment", "N01 does not run in g0a-docker"},
		{"N02 rewrite negative", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "N02", "rewrite", "negative" }, "outcome.declared", "pass"},
		{"X01 in g0a", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "X01", "second", "pass" }, "environment", "X01 does not run in g0a-podman"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"T2 in g0b", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "T2", "", "condition" }, "environment", "g0b"},
		{"T9 in g0b", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "T9", "", "fail" }, "environment", "g0b"},
		{"N01 in g0b", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "N01", "preserve", "pass" }, "environment", "N01 does not run in g0b"},
		{"M15-P2 without variant", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "M15-P2", "", "pass" }, "variant", "update"},
		{"X01 without variant", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "X01", "", "pass" }, "variant", "first, second"},
	})
	r := fixture(t, "g0a-baseline")
	r.Environment, r.CaseID, r.Variant, r.Outcome.Declared = "g0a-docker", "T9", "", "fail"
	noErrAt(t, r.Validate(), "caseID", "variant", "environment", "outcome.declared")
}

func TestDeclared(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"M01 fail", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "M01", "", "fail" }, "outcome.declared", "pass"},
		{"M20 pass", func(r *Run) { r.Outcome.Declared = "pass" }, "outcome.declared", "negative"},
	})
	r := fixture(t, "g0a-baseline")
	r.CaseID, r.Variant, r.Outcome.Declared = "selftest", "3", "fail"
	noErrAt(t, r.Validate(), "caseID", "variant", "outcome.declared")
	checkChanges(t, "g0b-baseline", []change{
		{"robustness pass", func(r *Run) { r.Purpose, r.Outcome.Declared = "robustness", "pass" }, "outcome.declared", "void"},
	})
	r = fixture(t, "g0b-baseline")
	reason := []Reason{"observation-requirement/capture-completeness: kernel drops"}
	r.Purpose, *r.Outcome = "robustness", Outcome{Declared: "void", DeclaredReasons: reason, Reasons: reason, Holds: true}
	noErrAt(t, r.Validate(), "outcome.declared")
}

func TestSmokeItems(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"M20 stop-relay", func(r *Run) { r.CaseID, r.Variant = "M20", "stop-relay" }, "variant", "port-block"},
	})
	r := minimal(t)
	r.CaseID, r.Variant = "M20", "port-block"
	noErrAt(t, r.Validate(), "caseID", "variant")
}

// toSmoke turns the kind fixture into a smoke run.
func toSmoke(r *Run) {
	r.Purpose, r.Verdict, r.Smoke = "smoke", nil, []SmokeCheck{{Name: "run", OK: true}}
	r.Series, r.PlanSHA256, r.Role = 0, "", ""
}

func TestFormalCaseID(t *testing.T) {
	checkChanges(t, "kind-formal", []change{
		{"m01", func(r *Run) { r.CaseID = "m01" }, "caseID", "match"},
		{"M1", func(r *Run) { r.CaseID = "M1" }, "caseID", "match"},
		{"M09-MVP", func(r *Run) { r.CaseID = "M09-MVP" }, "", ""},
		{"D11-G1", func(r *Run) { r.CaseID = "D11-G1" }, "", ""},
		{"NG15", func(r *Run) { r.CaseID = "NG15" }, "", ""},
		{"variant", func(r *Run) { r.Variant = "port-block" }, "", ""},
		{"smoke without case", func(r *Run) { toSmoke(r); r.CaseID = "" }, "caseID", "match"},
		{"smoke of no case", func(r *Run) { toSmoke(r); r.CaseID = "anything at all" }, "caseID", "match"},
		{"smoke", toSmoke, "", ""},
	})
	n := 0
	for line := range strings.SplitSeq(string(readFile(t, "../../../docs/acceptance.md")), "\n") {
		if f := strings.Split(line, " | "); len(f) > 2 && strings.HasPrefix(f[1], "G") {
			n++
			// A case may link to its section, a heading that is the case ID.
			id := strings.TrimPrefix(f[0], "| ")
			if inner, ok := strings.CutSuffix(id, ")"); ok && strings.HasPrefix(inner, "[") {
				if text, target, ok := strings.Cut(inner[1:], "]("); ok && !strings.ContainsAny(target, "()[] ") {
					id = text
					file, anchor, _ := strings.Cut(target, "#")
					found := false
					for l := range strings.Lines(string(readFile(t, "../../../docs/"+file))) {
						found = found || strings.HasPrefix(l, "#") && strings.TrimSpace(strings.TrimLeft(l, "#")) == id
					}
					if !found || anchor != strings.ToLower(id) {
						t.Errorf("acceptance case %s links to %s, want #%s and a heading %s in %s", id, target, strings.ToLower(id), id, file)
					}
				}
			}
			if !formalCaseID.MatchString(id) {
				t.Errorf("acceptance case %q does not match", id)
			}
		}
	}
	if n < 50 {
		t.Errorf("read %d cases from docs/acceptance.md", n)
	}
}

func TestPlanAndSeries(t *testing.T) {
	plan := SHA256(strings.Repeat("ab", 32))
	checkChanges(t, "lab-formal", []change{
		{"no plan", func(r *Run) { r.PlanSHA256 = "" }, "planSHA256", "is required for a formal run"},
		{"no series", func(r *Run) { r.Series = 0 }, "series", "is 0, want at least 1"},
		{"series 2", func(r *Run) { r.Series = 2 }, "", ""},
		{"no role", func(r *Run) { r.Role = "" }, "role", "is required for a formal run"},
		{"diagnostic", func(r *Run) { r.Role, r.Series, r.Diagnoses = "diagnostic", 2, 1 }, "", ""},
		{"diagnostic of nothing", func(r *Run) { r.Role, r.Series = "diagnostic", 2 }, "diagnoses", "is 0, want an earlier series, 1 to 1"},
		{"diagnostic of itself", func(r *Run) { r.Role, r.Series, r.Diagnoses = "diagnostic", 2, 2 }, "diagnoses", "is 2, want an earlier series, 1 to 1"},
		{"formal that diagnoses", func(r *Run) { r.Series, r.Diagnoses = 2, 1 }, "diagnoses", "is only for a diagnostic series"},
		{"variant", func(r *Run) { r.Variant = "reply-timeout" }, "", ""},
		{"variant forged", func(r *Run) { r.Variant = "Reply Timeout\nverdict.value: forged" }, "variant", "match"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"plan", func(r *Run) { r.PlanSHA256 = plan }, "planSHA256", "is only for formal runs"},
		{"series", func(r *Run) { r.Series = 1 }, "series", "is only for formal runs"},
		{"role", func(r *Run) { r.Role = "formal" }, "role", "is only for formal runs"},
		{"diagnoses", func(r *Run) { r.Diagnoses = 1 }, "diagnoses", "is only for formal runs"},
	})
}

func TestReruns(t *testing.T) {
	// rerun returns a rerun of the day before every fixture, at the hour.
	rerun := func(cat RerunCategory, hour int) Rerun {
		return Rerun{RunID(fmt.Sprintf("20261203T%02d0000Z-0001", hour)), cat, []Reason{"maintenance/steal-time: 0.12 at 08:00:05"}}
	}
	checkChanges(t, "lab-formal", []change{
		{"two void-or-invalid", func(r *Run) { r.Reruns = []Rerun{rerun("void-or-invalid", 1), rerun("void-or-invalid", 2)} }, "reruns", "at most 1"},
		{"void-or-invalid and environment", func(r *Run) { r.Reruns = []Rerun{rerun("environment", 1), rerun("void-or-invalid", 2)} }, "reruns", "at most 1"},
		{"maintenance and void-or-invalid", func(r *Run) { r.Reruns = []Rerun{rerun("maintenance", 1), rerun("void-or-invalid", 2)} }, "", ""},
		{"two maintenance", func(r *Run) { r.Reruns = []Rerun{rerun("maintenance", 1), rerun("maintenance", 2)} }, "reruns", "2 maintenance reruns, at most 1"},
		{"same run twice", func(r *Run) { r.Reruns = []Rerun{rerun("maintenance", 1), rerun("maintenance", 1)} }, "reruns[1].runID", "twice"},
		{"other", func(r *Run) { r.Reruns = []Rerun{rerun("other", 1)} }, "reruns[0].category", "not one of"},
		{"no reasons", func(r *Run) { r.Reruns[0].Reasons = nil }, "reruns[0].reasons", "at least one"},
		{"bad run ID", func(r *Run) { r.Reruns[0].RunID = "run-1" }, "reruns[0].runID", "match"},
		{"itself", func(r *Run) { r.Reruns[0].RunID = r.RunID }, "reruns[0].runID", "earlier"},
		{"later", func(r *Run) { r.Reruns[0].RunID = "20261211T080000Z-4b5c" }, "reruns[0].runID", "earlier"},
		{"t8-pause on M01", func(r *Run) { r.Reruns = []Rerun{rerun("t8-pause", 1)} }, "reruns[0].category", "T8"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"smoke", func(r *Run) { r.Reruns = []Rerun{rerun("maintenance", 1)} }, "reruns", "only"},
	})
	for n, want := range map[int]bool{3: true, 4: false} {
		r := fixture(t, "g0a-baseline")
		r.CaseID, r.Variant = "T8", "400ms"
		for hour := range n {
			r.Reruns = append(r.Reruns, rerun("t8-pause", hour))
		}
		if err := r.Validate(); want {
			noErrAt(t, err, "reruns", "reruns[0].category", "reruns[0].runID", "reruns[1].runID")
		} else {
			wantErr(t, err, "reruns", "at most 3")
		}
	}
}

func TestCommits(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"test 40", func(r *Run) { r.Commits.Test = Commit(strings.Repeat("a", 40)) }, "commits.test", "match"},
		{"g0b without lab", func(r *Run) { r.Commits.Lab = "" }, "commits.lab", "required"},
	})
	checkChanges(t, "g0a-baseline", []change{{"g0a without lab", func(r *Run) { r.Commits.Lab = "" }, "", ""}})
}

func TestOracleHash(t *testing.T) {
	sum := SHA256(strings.Repeat("e", 64))
	checkChanges(t, "g0a-smoke", []change{
		{"smoke", func(r *Run) { r.OracleSHA256 = sum }, "oracleSHA256", "smoke"},
		{"calibration", func(r *Run) { toCalibration(r); r.OracleSHA256 = sum }, "oracleSHA256", "calibration"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"baseline without", func(r *Run) { r.OracleSHA256 = "" }, "oracleSHA256", "required"},
		{"upper", func(r *Run) { r.OracleSHA256 = SHA256(strings.ToUpper(string(r.OracleSHA256))) }, "oracleSHA256", "match"},
	})
	checkChanges(t, "kind-formal", []change{
		{"kind with", func(r *Run) { r.OracleSHA256 = sum }, "oracleSHA256", "media"},
		{"UAs without calls", func(r *Run) { r.UAs = fixture(t, "g0a-baseline").UAs }, "oracleSHA256", "required"},
	})
}

func TestSeed(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"baseline without", func(r *Run) { r.Seed = nil }, "seed", "required"},
		{"call-order", func(r *Run) { r.Seed.Controls = append(r.Seed.Controls, "call-order") }, "seed.controls[3]", "not one of"},
		{"twice", func(r *Run) { r.Seed.Controls = append(r.Seed.Controls, "tone-phase") }, "seed.controls[3]", "twice"},
		{"inventory", func(r *Run) { r.Seed.Controls = append(r.Seed.Controls, "inventory") }, "", ""},
	})
	checkChanges(t, "g0a-smoke", []change{{"smoke without", func(r *Run) { r.Seed = nil }, "", ""}})
}

func TestResolved(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"unknown call", func(r *Run) { r.Resolved.RelayPorts[0].CallID = "x" }, "resolved.relayPorts[0].callID", "callIDs"},
		{"calls", func(r *Run) { r.Events.Calls++ }, "events.calls", "callIDs"},
		{"same call twice", func(r *Run) {
			r.Resolved.CallIDs = append(r.Resolved.CallIDs, r.Resolved.CallIDs[0])
			r.Events.Calls++
		}, "resolved.callIDs[1]", "twice"},
		{"negative", func(r *Run) { r.Events.NGCommands = -1 }, "events.ngCommands", "negative"},
		{"port 0", func(r *Run) { r.Resolved.RelayPorts[0].Port = 0 }, "resolved.relayPorts[0].port", "1 to 65535"},
		{"port 65536", func(r *Run) { r.Resolved.RelayPorts[0].Port = 65536 }, "resolved.relayPorts[0].port", "1 to 65535"},
		{"same port twice", func(r *Run) {
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, r.Resolved.RelayPorts[1])
		}, "resolved.relayPorts[4]", "twice"},
		{"same port with another number", func(r *Run) {
			p := r.Resolved.RelayPorts[1]
			p.Port++
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, p)
		}, "resolved.relayPorts[4]", "twice"},
		{"same call at a second relay", func(r *Run) {
			p := r.Resolved.RelayPorts[0]
			p.Relay, p.Port = "relay-2", 40000
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, p)
			r.Relays = append(r.Relays, r.Relays[0])
			r.Relays[1].Name = "relay-2"
		}, "", ""},
		{"port reused by a later call", func(r *Run) {
			p := r.Resolved.RelayPorts[0]
			p.CallID = "6e1f92@ua-a"
			r.Resolved.CallIDs, r.Resolved.RelayPorts, r.Events.Calls = append(r.Resolved.CallIDs, p.CallID), append(r.Resolved.RelayPorts, p), 2
		}, "", ""},
		{"RTP ports only", func(r *Run) {
			r.Resolved.RelayPorts = []RelayPort{r.Resolved.RelayPorts[0], r.Resolved.RelayPorts[2]}
		}, "", ""},
		{"sctp", func(r *Run) { r.Resolved.RelayPorts[0].Component = "sctp" }, "resolved.relayPorts[0].component", "not one of"},
		{"no component", func(r *Run) { r.Resolved.RelayPorts[0].Component = "" }, "resolved.relayPorts[0].component", "required"},
	})
	// One fixture has the RTP and RTCP ports towards both UAs, one the RTP ports only.
	if four, two := len(fixture(t, "g0a-baseline").Resolved.RelayPorts), len(fixture(t, "g0a-smoke").Resolved.RelayPorts); four != 4 || two != 2 {
		t.Errorf("g0a-baseline has %d relay ports and g0a-smoke %d", four, two)
	}
}

func TestNGRequests(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"0 bytes", func(r *Run) { r.NGRequests[0].Bytes = 0 }, "ngRequests[0].bytes", "positive"},
		{"before start", func(r *Run) { r.NGRequests[0].At = r.Start.Add(-1) }, "ngRequests[0].at", "between"},
		{"after end", func(r *Run) { r.NGRequests[0].At = r.End.Add(1) }, "ngRequests[0].at", "between"},
		{"at end", func(r *Run) { r.NGRequests[0].At = r.End }, "", ""},
		{"at start", func(r *Run) { r.NGRequests[0].At = r.Start }, "", ""},
	})
}

func TestFilePaths(t *testing.T) {
	for p, ok := range map[RelPath]bool{
		"analysis.json": true, "ua-a/rec_1.wav": true, "a/b/c.d": true, "0/a..b": true,
		"/tmp/a.wav": false, "ua-a/../x": false, "..": false, "./x": false, ".": false, "ua-a/": false, "ua-a//x": false,
		`ua-a\x`: false, "C:/x": false, "c:x": false, "a:b": false, "a\x00b": false, "a\nb": false, "a b": false,
		"A.txt": false, "caf\u00e9.txt": false, "cafe\u0301.txt": false, ".hidden": false, "-rf": false, "a/-b": false,
	} {
		r := fixture(t, "g0a-baseline")
		r.Files[0].Path = p
		if err := r.Validate(); ok {
			noErrAt(t, err, "files[0].path")
		} else {
			wantErr(t, err, "files[0].path", "match")
		}
	}
}

func TestFiles(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"empty path", func(r *Run) { r.Files[0].Path = "" }, "files[0].path", "required"},
		{"mp3", func(r *Run) { r.Files[0].Kind = "mp3" }, "files[0].kind", "not one of"},
		{"gate fault files", func(r *Run) {
			for _, k := range []string{"fault-config", "fault-hits"} {
				r.Files = append(r.Files, File{ID: ID(k), Kind: FileKind(k), Path: RelPath("relay/" + k), SHA256: r.Files[0].SHA256, Bytes: r.Files[0].Bytes})
			}
		}, "", ""},
		{"same path", func(r *Run) {
			r.Files = append(r.Files[:1:1], File{ID: "other", Kind: "wav", Path: r.Files[0].Path, SHA256: r.Files[0].SHA256, Bytes: r.Files[0].Bytes})
		}, "files[1].path", "twice"},
		{"short hash", func(r *Run) { r.Files[0].SHA256 = r.Files[0].SHA256[1:] }, "files[0].sha256", "match"},
		{"negative size", func(r *Run) { r.Files[0].Bytes = -1 }, "files[0].bytes", "negative"},
		{"same id", func(r *Run) { r.Files = append(r.Files[:1], r.Files[0]) }, "files[1].id", "twice"},
	})
}

func TestUAs(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"argv", func(r *Run) { r.UAs[0].Argv[0] = "/usr/bin/pjsua" }, "uas[0].argv", "pjsua"},
		{"wav kind", func(r *Run) { r.UAs[0].WAV = "analysis" }, "uas[0].wav", "want wav"},
		{"wav missing", func(r *Run) { r.UAs[0].WAV = "nowhere" }, "uas[0].wav", "not in files"},
		{"no log", func(r *Run) { r.UAs[0].Log = "" }, "", ""},
		{"no wavPoll", func(r *Run) { r.UAs[0].WAVPoll = "" }, "uas[0]", "cannot pass"},
		{"same name", func(r *Run) { r.UAs[1].Name = r.UAs[0].Name }, "uas[1].name", "twice"},
		{"bad host", func(r *Run) { r.UAs[0].Host = "UA A" }, "uas[0].host", "match"},
		{"no UAs", func(r *Run) { r.UAs = nil }, "uas", "required"},
	})
	mustValid(t, fixture(t, "kind-formal"))
}

func TestSmokeRunFailedUAs(t *testing.T) {
	fail := func(r *Run) { r.Smoke[0].OK, r.Smoke[0].Error = false, "pjsua of ua-a exited" }
	checkChanges(t, "g0a-smoke", []change{
		{"no UAs", func(r *Run) { fail(r); r.UAs, r.Directions, r.Resolved.RelayPorts = nil, nil, nil }, "", ""},
		{"empty argv", func(r *Run) { fail(r); r.UAs = r.UAs[:1]; r.UAs[0].Argv = nil }, "uas[0].argv", "pjsua"},
		{"killed UA", func(r *Run) { fail(r); u := &r.UAs[1]; u.WAV, u.Log, u.Stdout, u.WAVPoll = "", "", "", "" }, "", ""},
		{"killed UA, run ok", func(r *Run) { u := &r.UAs[1]; u.WAV, u.Log, u.Stdout, u.WAVPoll = "", "", "", "" }, "uas[1]", "cannot pass"},
	})
	checkChanges(t, "lab-formal", []change{
		{"PASS without a recording", func(r *Run) { r.UAs[0].WAV = "" }, "uas[0]", "cannot pass"},
	})
}

func TestRelays(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"empty argv", func(r *Run) { r.Relays[0].Argv = nil }, "relays[0].argv", "required"},
		{"same name", func(r *Run) { r.Relays = append(r.Relays, r.Relays[0]) }, "relays[1].name", "twice"},
		{"port of no relay", func(r *Run) { r.Resolved.RelayPorts[0].Relay = "relay-9" }, "resolved.relayPorts[0].relay", "not in relays"},
		{"port towards no UA", func(r *Run) { r.Resolved.RelayPorts[0].UA = "ua-z" }, "resolved.relayPorts[0].ua", "not in uas"},
		{"port without a UA", func(r *Run) { r.Resolved.RelayPorts[0].UA = "" }, "resolved.relayPorts[0].ua", "not in uas"},
		{"NG request to no relay", func(r *Run) { r.NGRequests[0].Relay = "relay-9" }, "ngRequests[0].relay", "not in relays"},
	})
}

// image returns the index of the image called name.
func image(r *Run, name string) int {
	return slices.IndexFunc(r.Build.Images, func(i Image) bool { return i.Name == name })
}

func TestPatchHash(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"content changed", func(r *Run) { r.Build.Images[image(r, "pjsua")].Upstream.Patch.Content += " " }, "build.images[0].upstream.patch.sha256", "content"},
	})
}

func TestImages(t *testing.T) {
	ours := func(r *Run) *Image { return &r.Build.Images[image(r, "pjsua")] }
	kamailio := func(r *Run) *Image { return &r.Build.Images[image(r, "kamailio")] }
	checkChanges(t, "g0a-baseline", []change{
		{"no prefix", func(r *Run) { ours(r).ID = ImageID(strings.TrimPrefix(string(ours(r).ID), "sha256:")) }, "build.images[0].id", "match"},
		{"ours without base", func(r *Run) { ours(r).Base = "" }, "build.images[0].base", "required"},
		{"ours without sbom", func(r *Run) { ours(r).SBOM = "" }, "build.images[0].sbom", "required"},
		{"ours with repoDigest", func(r *Run) { ours(r).RepoDigest = kamailio(r).RepoDigest }, "build.images[0].repoDigest", "local"},
		{"pulled without repoDigest", func(r *Run) { kamailio(r).RepoDigest = "" }, "build.images[2].repoDigest", "required"},
		{"neither", func(r *Run) { kamailio(r).Ref = "docker.io/library/debian:trixie" }, "build.images[2].ref", "digest"},
		{"UA image unknown", func(r *Run) { r.UAs[0].Image = ImageID("sha256:" + strings.Repeat("0", 64)) }, "uas[0].image", "build.images"},
		{"relay image unknown", func(r *Run) { r.Relays[0].Image = ImageID("sha256:" + strings.Repeat("0", 64)) }, "relays[0].image", "build.images"},
		{"sbom kind", func(r *Run) { ours(r).SBOM = r.UAs[0].WAV }, "build.images[0].sbom", "want sbom"},
		{"no images", func(r *Run) { r.Build.Images, r.UAs, r.Relays = nil, nil, nil }, "build.images", "at least one"},
		{"upstream 40", func(r *Run) { ours(r).Upstream.Commit = "bd4a7189d83d94237b6f42f3b8274664dbe6ff94" }, "", ""},
		{"no patch", func(r *Run) { ours(r).Upstream.Patch = nil }, "", ""},
		{"no version", func(r *Run) { kamailio(r).Upstream.Version = "" }, "build.images[2].upstream.version", "required"},
		{"ours without apt snapshot", func(r *Run) { ours(r).AptSnapshot = nil }, "build.images[0].aptSnapshot", "required"},
		{"ours without upstream commit", func(r *Run) { ours(r).Upstream.Commit = "" }, "build.images[0].upstream.commit", "required"},
		{"packages only", func(r *Run) { ours(r).Upstream = Upstream{Version: "nftables 1.1.3-1", FromPackages: true} }, "", ""},
		{"packages with a commit", func(r *Run) { ours(r).Upstream.Patch, ours(r).Upstream.FromPackages = nil, true },
			"build.images[0].upstream.fromPackages", "commit"},
		{"packages with a patch", func(r *Run) { ours(r).Upstream.Commit, ours(r).Upstream.FromPackages = "", true },
			"build.images[0].upstream.fromPackages", "patch"},
		{"pulled from packages", func(r *Run) { kamailio(r).Upstream.FromPackages = true }, "build.images[2].upstream.fromPackages", "we build"},
		{"twice", func(r *Run) { r.Build.Images = append(r.Build.Images, r.Build.Images[0]) }, "build.images[3]", "twice"},
		{"same ID", func(r *Run) {
			r.Build.Images = append(r.Build.Images, r.Build.Images[0])
			r.Build.Images[3].Name = "pjsua-2"
		}, "build.images[3]", "twice"},
		{"same name", func(r *Run) {
			r.Build.Images = append(r.Build.Images, r.Build.Images[0])
			r.Build.Images[3].ID = ImageID("sha256:" + strings.Repeat("0", 64))
		}, "build.images[3]", "twice"},
	})
	r := fixture(t, "g0a-baseline")
	if k := kamailio(&r); k.AptSnapshot != nil || k.SBOM != "" || k.Base != "" {
		t.Errorf("the Kamailio fixture image has build inputs: %+v", k)
	}
}

func TestPjsuaBuild(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"UAs without pjsua", func(r *Run) { r.Build.Pjsua = nil }, "build.pjsua", "required"},
		{"no configure args", func(r *Run) { r.Build.Pjsua.ConfigureArgs = nil }, "", ""},
	})
}

func TestTools(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"no tcpdump", func(r *Run) { r.Build.Tools.Tcpdump = "" }, "build.tools.tcpdump", "required"},
		{"no sipp", func(r *Run) { r.Build.Tools.SIPp = "" }, "", ""},
		{"media without pjsua", func(r *Run) { r.Build.Tools.Pjsua = "" }, "build.tools.pjsua", "required"},
	})
	if r := fixture(t, "kind-formal"); r.Build.Tools.Pjsua != "" {
		t.Error("kind-formal has a pjsua version")
	}
}

func TestKernels(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"laptop", func(r *Run) { r.Build.Kernels[0].Role = "laptop" }, "build.kernels[0].role", "not one of"},
		{"no lab-host", func(r *Run) { r.Build.Kernels = r.Build.Kernels[1:] }, "build.kernels", "lab-host"},
		{"none", func(r *Run) { r.Build.Kernels = nil }, "build.kernels", "at least one"},
		{"host twice", func(r *Run) { r.Build.Kernels = append(r.Build.Kernels, r.Build.Kernels[1]) }, "build.kernels[4].host", "twice"},
		{"no release", func(r *Run) { r.Build.Kernels[0].Release = "" }, "build.kernels[0].release", "required"},
	})
}

func TestHosts(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"hostname", func(r *Run) { r.Build.Kernels[0].Host = "build-7" }, "build.kernels[0].host", "g0a-host"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"vm ua-1", func(r *Run) { r.Build.Kernels[1].Host = "ua-1" }, "", ""},
		{"vm name", func(r *Run) { r.Build.Kernels[1].Host = "UA_1" }, "build.kernels[1].host", "match"},
		{"capture host", func(r *Run) { r.Captures[0].Host = "ua-9" }, "captures[0].host", "build.kernels"},
		{"injection host", func(r *Run) { r.Injections[0].Host = "ua-9" }, "injections[0].host", "build.kernels"},
		{"clock host", func(r *Run) { r.Injections[0].Clock = "CLOCK_REALTIME@ci-runner" }, "injections[0].clock", "build.kernels"},
		{"clock without host", func(r *Run) { r.Injections[0].Clock = "CLOCK_REALTIME" }, "injections[0].clock", "@"},
	})
}

// cfgRead returns the index of the read of group.name at at.
func cfgRead(k *Kamailio, at CfgReadAt, group, name string) int {
	return slices.IndexFunc(k.CfgReads, func(c CfgRead) bool { return c.At == at && c.Group == group && c.Name == name })
}

func TestG2(t *testing.T) {
	// The chart gives the Pod g2.cfg without its final newline.
	g2cfg := SHA256(fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(kamailio.G2, []byte("\n")))))
	withG2 := func(r *Run) {
		for _, id := range []ID{"set-authority", "control-term"} {
			r.Files = append(r.Files, File{ID: id, Kind: "api-snapshot", Path: RelPath("api/" + id + ".json"), SHA256: r.Files[0].SHA256, Bytes: r.Files[0].Bytes})
		}
		// As the executor Pod's status gives it; the lab builds no executor with its images.
		executor := PodImage{Ref: OurImages + "voip-kamailio-executor:4f0c2a9d", Digest: ImageID("sha256:" + strings.Repeat("7", 64))}
		r.G2 = &G2{WitnessSource: "kamailio", ExecutorImage: executor, UAListSHA256: r.Kamailio.CfgSHA256,
			GuardLines: map[string]int64{"G2-EVIDENCE-SOURCE": 0, "G2-SHARED-ADDRESS": 2, "G2-UNLISTED-DESTINATION": 0}, Replies403: new(int64(1)),
			SetAuthority: "set-authority", ControlTerm: "control-term"}
	}
	with := func(f func(r *Run)) func(r *Run) { return func(r *Run) { withG2(r); f(r) } }
	// judged is a run of cfg as path judge -formal leaves it: with a judgment of kind path.
	judged := func(cfg RelPath) func(r *Run) {
		return func(r *Run) {
			r.Files = append(r.Files, File{ID: "kamailio-cfg", Kind: "kamailio-cfg", Path: cfg, SHA256: g2cfg, Bytes: 1})
			j := Judgment{ID: "path-drawn", Kind: "path", Result: "holds", Evidence: []ID{"kamailio-cfg"}}
			r.Judgments = append(r.Judgments, j)
		}
	}
	guards := func(r *Run, result JudgmentResult) {
		why := map[JudgmentResult]Reason{"void": "observation-requirement/path-kamailio-guards: no G2-READY line",
			"fail": "content/path-kamailio-guards: the log has 1 G2-FORBIDDEN lines"}[result]
		j := Judgment{ID: "path-kamailio-guards", Kind: "path", Result: result, Evidence: []ID{"kamailio-cfg"}}
		if why != "" {
			j.Reasons = []Reason{why}
			r.Verdict = &Verdict{Value: "INVALID", Cause: "unknown", Reasons: []Reason{why}}
		}
		if result == "fail" {
			r.Verdict.Value = "FAIL"
		}
		r.Judgments = append(r.Judgments, j)
	}
	noCounts := func(r *Run) { r.G2.GuardLines, r.G2.Replies403 = nil, nil }
	checkChanges(t, "lab-formal", []change{
		{"g2", withG2, "", ""},
		// The run's own run.json, written before path judge -formal, has no g2.
		{"g2.cfg without g2", func(r *Run) { r.Kamailio.CfgSHA256 = g2cfg }, "", ""},
		{"unjudged g2.cfg run without g2", func(r *Run) {
			judged("kamailio/g2.cfg")(r)
			r.Judgments = r.Judgments[:len(r.Judgments)-1]
		}, "", ""},
		{"judged g2.cfg run without g2", judged("kamailio/g2.cfg"), "g2", "required"},
		// Without a countable Kamailio log the record has no counts, and
		// the guards' judgment is void; the record itself is still needed.
		{"void guards without g2", func(r *Run) { judged("kamailio/g2.cfg")(r); guards(r, "void") }, "g2", "required"},
		{"void guards without counts", with(func(r *Run) { judged("kamailio/g2.cfg")(r); guards(r, "void"); noCounts(r) }), "", ""},
		{"failed guards without counts", with(func(r *Run) { judged("kamailio/g2.cfg")(r); guards(r, "fail"); noCounts(r) }),
			"g2.guardLines", "required unless path-kamailio-guards is void"},
		{"another void judgment without counts", with(func(r *Run) {
			judged("kamailio/g2.cfg")(r)
			r.Judgments[len(r.Judgments)-1].Result = "void"
			r.Judgments[len(r.Judgments)-1].Reasons = []Reason{"observation-requirement/path-drawn: no inventory"}
			guards(r, "holds")
			noCounts(r)
			r.Verdict = &Verdict{Value: "INVALID", Cause: "unknown", Reasons: []Reason{"observation-requirement/path-drawn: no inventory"}}
		}), "g2.guardLines", "required unless path-kamailio-guards is void"},
		{"guard lines without replies403", with(func(r *Run) { r.G2.Replies403 = nil }), "g2.replies403", "required with guardLines"},
		{"replies403 without guard lines, void guards", with(func(r *Run) { judged("kamailio/g2.cfg")(r); guards(r, "void"); r.G2.GuardLines = nil }),
			"g2.guardLines", "want a count"},
		{"judged g2.cfg run with g2", with(judged("kamailio/g2.cfg")), "", ""},
		{"judged run of another cfg without g2", judged("kamailio/g0.cfg"), "", ""},
		{"g2.cfg with a malformed g2", with(func(r *Run) { r.Kamailio.CfgSHA256, r.G2.Replies403 = g2cfg, new(int64(-1)) }), "g2.replies403", "negative"},
		{"witness source", with(func(r *Run) { r.G2.WitnessSource = "postgres" }), "g2.witnessSource", "not one of"},
		{"released executor", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = "ghcr.io/thc1006/dra-voip/voip-kamailio-executor@" + string(r.G2.ExecutorImage.Digest)
		}), "", ""},
		{"executor through kind's registry", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = "localhost:5001/dra-voip/voip-kamailio-executor@" + string(r.G2.ExecutorImage.Digest)
		}), "", ""},
		{"executor of another repository", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-relay:4f0c2a9d" }), "g2.executorImage.ref", "not a reference"},
		{"executor's repository as a prefix", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor-x:1" }), "g2.executorImage.ref", "not a reference"},
		{"executor at another host", with(func(r *Run) { r.G2.ExecutorImage.Ref = "example.com/dra-voip/voip-kamailio-executor:1" }), "g2.executorImage.ref", "not a reference"},
		{"executor ref with a bad digest", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor@garbage" }), "g2.executorImage.ref", "not a reference"},
		{"executor ref with an empty tag", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:" }), "g2.executorImage.ref", "not a reference"},
		{"executor ref with a bad tag", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:bad tag!" }), "g2.executorImage.ref", "not a reference"},
		{"executor under a path that ends in localhost", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = "example.com/localhost/dra-voip/voip-kamailio-executor:1"
		}), "g2.executorImage.ref", "not a reference"},
		{"executor of another ghcr owner", with(func(r *Run) { r.G2.ExecutorImage.Ref = "ghcr.io/someone/dra-voip/voip-kamailio-executor:1" }), "g2.executorImage.ref", "not a reference"},
		{"executor tag starting with .", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:.1" }), "g2.executorImage.ref", "not a reference"},
		{"executor tag starting with -", with(func(r *Run) { r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:-1" }), "g2.executorImage.ref", "not a reference"},
		{"executor tag of 128 characters", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:" + strings.Repeat("a", 128)
		}), "", ""},
		{"executor tag of 129 characters", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor:" + strings.Repeat("a", 129)
		}), "g2.executorImage.ref", "not a reference"},
		{"executor at a port that is no number", with(func(r *Run) { r.G2.ExecutorImage.Ref = "localhost:x/dra-voip/voip-kamailio-executor:1" }), "g2.executorImage.ref", "not a reference"},
		{"executor ref of another digest", with(func(r *Run) {
			r.G2.ExecutorImage.Ref = OurImages + "voip-kamailio-executor@sha256:" + strings.Repeat("8", 64)
		}), "g2.executorImage.ref", "but digest is"},
		{"executor digest", with(func(r *Run) { r.G2.ExecutorImage.Digest = "sha256:abc" }), "g2.executorImage.digest", ""},
		{"guard missing", with(func(r *Run) { delete(r.G2.GuardLines, "G2-SHARED-ADDRESS") }), "g2.guardLines", "G2-SHARED-ADDRESS"},
		{"guard negative", with(func(r *Run) { r.G2.GuardLines["G2-SHARED-ADDRESS"] = -1 }), "g2.guardLines", "want a count"},
		{"other guard", with(func(r *Run) { r.G2.GuardLines["G2-OTHER"] = 0 }), "g2.guardLines", "has 4 guards"},
		{"replies403 negative", with(func(r *Run) { r.G2.Replies403 = new(int64(-1)) }), "g2.replies403", "negative"},
		{"control term kind", with(func(r *Run) { r.G2.ControlTerm = r.Files[0].ID }), "g2.controlTerm", "api-snapshot"},
		{"set authority kind", with(func(r *Run) { r.G2.SetAuthority = r.Files[0].ID }), "g2.setAuthority", "api-snapshot"},
		{"renamed guard", with(func(r *Run) {
			delete(r.G2.GuardLines, "G2-SHARED-ADDRESS")
			r.G2.GuardLines["G2-SHARED-ROUTE"] = 2
		}), "g2.guardLines", "G2-SHARED-ADDRESS"},
	})
}

func TestKamailio(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"image", func(r *Run) { r.Kamailio.Image = ImageID("sha256:" + strings.Repeat("0", 64)) }, "kamailio.image", "build.images"},
		{"no ping_mode", func(r *Run) { delete(r.Kamailio.Modparams, "rtpengine.ping_mode") }, "kamailio.modparams", "rtpengine.ping_mode"},
		{"default", func(r *Run) { r.Kamailio.Modparams["rtpengine.ping_interval"] = "default" }, "kamailio.modparams", "number"},
		{"no end read", func(r *Run) {
			r.Kamailio.CfgReads = slices.Delete(r.Kamailio.CfgReads, 3, 4)
		}, "kamailio.cfgReads", "end tm.cancel_b_method"},
		{"middle", func(r *Run) { r.Kamailio.CfgReads[0].At = "middle" }, "kamailio.cfgReads[0].at", "not one of"},
		{"extra read", func(r *Run) {
			r.Kamailio.CfgReads = append(r.Kamailio.CfgReads, CfgRead{At: "start", Group: "core", Name: "debug", Value: "2"})
		}, "kamailio.cfgReads", "want 4"},
		{"config without reason", func(r *Run) { r.Kamailio.CfgReads[1].Source = "config" }, "kamailio.cfgReads[1].reason", "required"},
		{"unknown source", func(r *Run) { r.Kamailio.CfgReads[1].Source = "guess" }, "kamailio.cfgReads[1].source", "not one of"},
		{"reason for rpc", func(r *Run) { r.Kamailio.CfgReads[1].Reason = "why" }, "kamailio.cfgReads[1].reason", "only"},
		{"no Kamailio", func(r *Run) { r.Kamailio = nil }, "kamailio", "required"},
	})
	fromConfig := fixture(t, "g0a-baseline")
	fromConfig.Kamailio.CfgReads[1].Source, fromConfig.Kamailio.CfgReads[1].Reason = "config", "cfg.get refuses a variable with a fixup"
	mustValid(t, fromConfig)
	if i := cfgRead(fixture(t, "g0a-baseline").Kamailio, "end", "tm", "cancel_b_method"); i != 3 {
		t.Fatalf("end tm.cancel_b_method is read %d", i)
	}
	mustValid(t, fixture(t, "kind-formal"))
	twice := bytes.Replace(readFile(t, "testdata/g0a-baseline.json"), []byte(`"rtpengine.ping_mode": "1"`), []byte(`"rtpengine.ping_mode": "1", "rtpengine.ping_mode": "0"`), 1)
	if _, err := Decode(bytes.NewReader(twice)); err == nil || !strings.Contains(err.Error(), "kamailio.modparams.rtpengine.ping_mode: appears twice") {
		t.Errorf("a modparam twice: err = %v", err)
	}
}

func TestSmokeRunFailedKamailio(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"run failed", func(r *Run) { r.Smoke[0].OK, r.Smoke[0].Error, r.Kamailio = false, "kamailio exited", nil }, "", ""},
		{"run ok", func(r *Run) { r.Kamailio = nil }, "kamailio", "required"},
	})
}

func TestPlatformAndKubernetes(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"no platform", func(r *Run) { r.Build.Platform = nil }, "build.platform", "required"},
		{"no flannel", func(r *Run) { r.Build.Kubernetes.Flannel = "" }, "build.kubernetes.flannel", "required"},
		{"no CNI plugins", func(r *Run) { r.Build.Kubernetes.CNIPlugins = "" }, "build.kubernetes.cniPlugins", "required"},
		{"no Helm chart", func(r *Run) { r.Build.Kubernetes.HelmChart = "" }, "", ""},
		{"no runc", func(r *Run) { r.Build.Kubernetes.Runc = "" }, "build.kubernetes.runc", "required"},
		{"no containerd", func(r *Run) { r.Build.Kubernetes.Containerd = "" }, "build.kubernetes.containerd", "required"},
		{"no QEMU", func(r *Run) { r.Build.Platform.QEMU = "" }, "build.platform.qemu", "required"},
	})
	checkChanges(t, "kind-formal", []change{
		{"no Kubernetes", func(r *Run) { r.Build.Kubernetes = nil }, "build.kubernetes", "required"},
		{"no flannel", func(r *Run) { r.Build.Kubernetes.Flannel = "" }, "", ""},
	})
	if r := fixture(t, "g0a-baseline"); r.Build.Platform != nil || r.Build.Kubernetes != nil {
		t.Error("g0a-baseline has a platform or Kubernetes")
	}
}

func TestVMBoot(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"no boot", func(r *Run) { r.Build.Kernels[1].Boot = nil }, "build.kernels[1].boot", "required"},
		{"short hash", func(r *Run) { r.Build.Kernels[1].Boot.KernelSHA256 = r.Build.Kernels[1].Boot.KernelSHA256[1:] }, "build.kernels[1].boot.kernelSHA256", "match"},
		{"relative kernel", func(r *Run) { r.Build.Kernels[1].Boot.KernelPath = "vmlinuz" }, "build.kernels[1].boot.kernelPath", "absolute"},
		{"no cmdline", func(r *Run) { r.Build.Kernels[1].Boot.Cmdline = "" }, "build.kernels[1].boot.cmdline", "required"},
		{"relative initrd", func(r *Run) { r.Build.Kernels[1].Boot.InitrdPath = "initrd.img" }, "build.kernels[1].boot.initrdPath", "absolute"},
		{"no /proc/cmdline", func(r *Run) { r.Build.Kernels[1].Boot.ProcCmdline = "" }, "build.kernels[1].boot.procCmdline", "required"},
		{"record kind", func(r *Run) { r.Build.Kernels[1].Boot.Record = r.UAs[0].WAV }, "build.kernels[1].boot.record", "want boot-check"},
		{"lab-host boot", func(r *Run) { r.Build.Kernels[0].Boot = r.Build.Kernels[1].Boot }, "build.kernels[0].boot", "VM"},
	})
	checkChanges(t, "kind-formal", []change{
		{"vm", func(r *Run) { r.Build.Kernels[0].Role, r.Build.Kernels[0].Host = "vm", "node-1" }, "build.kernels[0].role", "kind"},
	})
}

func TestCaptureFilter(t *testing.T) {
	sum := func(s string) SHA256 { return SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(s)))) }
	checkChanges(t, "g0a-baseline", []change{
		{"hash without filter", func(r *Run) { r.Captures[0].FilterSHA256 = sum("") }, "captures[0].filterSHA256", "no filter"},
		{"wrong hash", func(r *Run) { r.Captures[0].Filter, r.Captures[0].FilterSHA256 = "udp", sum("tcp") }, "captures[0].filterSHA256", "filter"},
		{"filter without hash", func(r *Run) { r.Captures[0].Filter = "udp" }, "captures[0].filterSHA256", "filter"},
		{"G0a filter", func(r *Run) { r.Captures[0].Filter, r.Captures[0].FilterSHA256 = "udp", sum("udp") }, "captures[0].filter", "only a G0b capture"},
		// Not even on a capture of the NG backend, in either runtime.
		{"G0a NG backend filter", func(r *Run) {
			r.Captures[0].Filter, r.Captures[0].FilterSHA256, r.CaptureHealth[0].Expect = "udp", sum("udp"), "ng-backend"
		}, "captures[0].filter", "only a G0b capture"},
		{"G0a docker filter", func(r *Run) {
			r.Environment, r.Captures[0].Filter, r.Captures[0].FilterSHA256 = "g0a-docker", "udp", sum("udp")
			r.CaptureHealth[0].Expect = "ng-backend"
		}, "captures[0].filter", "only a G0b capture"},
		// Not even on a VM's lo.
		{"G0a lo filter on a VM", func(r *Run) {
			r.Build.Kernels = append(r.Build.Kernels, Kernel{Host: "vm-1", Role: "vm", Release: r.Build.Kernels[0].Release})
			r.Captures[0].Host, r.Captures[0].Interface = "vm-1", "lo"
			r.Captures[0].Filter, r.Captures[0].FilterSHA256, r.CaptureHealth[0].Expect = "udp", sum("udp"), "ng-backend"
		}, "captures[0].filter", "only a G0b capture"},
		{"filter without validation", func(r *Run) {
			r.Captures[0].Filter, r.Captures[0].FilterSHA256 = "udp", sum("udp")
		}, "captures[0].filterValidation", "required"},
	})
	checkChanges(t, "lab-formal", []change{
		{"validation kind", func(r *Run) { r.Captures[0].FilterValidation = r.Captures[0].PCAP }, "captures[0].filterValidation", "want filter-validation"},
	})
	// A G0b capture of the NG backend, on a relay VM's lo, may take a
	// filter with its validation, as a lab run's; a tap or the bridge may
	// not, whatever its health expects.
	validated := func(r *Run) {
		r.Captures[0].Filter, r.Captures[0].FilterSHA256 = "tcp port 26001", sum("tcp port 26001")
		r.Files = append(r.Files, File{ID: "tap-lm-ua-1-filter-validation", Kind: "filter-validation", Path: "capture/tap-lm-ua-1-filter.txt",
			SHA256: SHA256(strings.Repeat("e", 64)), Bytes: 120})
		r.Captures[0].FilterValidation = "tap-lm-ua-1-filter-validation"
	}
	backend := func(r *Run) {
		validated(r)
		r.Captures[0].Host, r.Captures[0].Interface, r.CaptureHealth[0].Expect = "worker-a", "lo", "ng-backend"
	}
	relayVM := func(r *Run) {
		backend(r)
		r.Captures[0].Interface, r.CaptureHealth[0].Expect = "any", "relay-vm"
	}
	// A smoke run that failed before the call has no health to read.
	failedSmoke := func(r *Run) {
		r.Purpose, r.Smoke, r.CaptureHealth = "smoke", []SmokeCheck{{Name: "run", OK: false, Error: "the call did not start"}}, nil
		r.Outcome, r.OracleSHA256, r.CaseID, r.Variant = nil, "", "M01", ""
	}
	checkChanges(t, "g0b-baseline", []change{
		{"G0b NG backend filter", backend, "", ""},
		{"G0b NG backend filter without health", func(r *Run) { backend(r); failedSmoke(r) }, "", ""},
		{"G0b tap filter", validated, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b tap filter without health", func(r *Run) { validated(r); failedSmoke(r) }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b tap expecting ng-backend", func(r *Run) { validated(r); r.CaptureHealth[0].Expect = "ng-backend" }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b VM tap expecting ng-backend", func(r *Run) { backend(r); r.Captures[0].Interface = "lm-worker-a" }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b relay VM filter of eth0", func(r *Run) { backend(r); r.Captures[0].Interface, r.CaptureHealth[0].Expect = "eth0", "" },
			"captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b lab-host lo expecting ng-backend", func(r *Run) { validated(r); r.Captures[0].Interface, r.CaptureHealth[0].Expect = "lo", "ng-backend" },
			"captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b lo filter expecting another", func(r *Run) { backend(r); r.CaptureHealth[0].Expect = "" }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b relay VM filter of any", relayVM, "", ""},
		{"G0b any filter expecting ng-backend", func(r *Run) { relayVM(r); r.CaptureHealth[0].Expect = "ng-backend" }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b lo filter expecting relay-vm", func(r *Run) { backend(r); r.CaptureHealth[0].Expect = "relay-vm" }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b lab-host any expecting relay-vm", func(r *Run) { relayVM(r); r.Captures[0].Host = r.Build.Kernels[0].Host }, "captures[0].filter", "only a G0b capture of the NG backend"},
		{"G0b filter without validation", func(r *Run) { backend(r); r.Captures[0].FilterValidation = "" }, "captures[0].filterValidation", "required"},
		{"G0b validation kind", func(r *Run) { backend(r); r.Captures[0].FilterValidation = r.Captures[0].PCAP }, "captures[0].filterValidation", "want filter-validation"},
	})
}

func TestCaptureDrops(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"unknown", func(r *Run) { r.Captures[0].StatsPrinted, r.Captures[0].KernelDrops = false, nil; settle(r) }, "", ""},
		{"negative", func(r *Run) { r.Captures[0].KernelDrops = new(-1) }, "captures[0].kernelDrops", "negative"},
		{"negative interface", func(r *Run) { r.Captures[0].DroppedByInterface = new(-1) }, "captures[0].droppedByInterface", "negative"},
	})
	data := bytes.Replace(readFile(t, "testdata/g0a-baseline.json"), []byte(`"kernelDrops": 0,`), nil, 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "captures[0].kernelDrops: missing") {
		t.Errorf("without kernelDrops: err = %v", err)
	}
}

func TestCapturePromisc(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"podman", func(r *Run) { r.Captures[0].Promisc = nil }, "captures[0].promisc", "required"},
		{"docker", func(r *Run) { r.Environment, r.Captures[0].Promisc = "g0a-docker", nil }, "captures[0].promisc", "required"},
	})
	checkChanges(t, "g0b-baseline", []change{{"g0b", func(r *Run) { r.Captures[0].Promisc = nil }, "", ""}})
}

func TestCaptureIDs(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"pcap kind", func(r *Run) { r.Captures[0].PCAP = r.Captures[0].StderrFile }, "captures[0].pcap", "want pcap"},
		{"stderr kind", func(r *Run) { r.Captures[0].StderrFile = r.Captures[0].PCAP }, "captures[0].stderrFile", "want tcpdump-stderr"},
		{"same as a file", func(r *Run) { r.Captures[0].ID = r.Files[0].ID }, "captures[0].id", "twice"},
		{"no captures", func(r *Run) { r.Captures = nil }, "captures", "required"},
	})
}

func TestCaptureFields(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"snaplen 0", func(r *Run) { r.Captures[0].Snaplen = 0 }, "captures[0].snaplen", "positive"},
		{"no interface", func(r *Run) { r.Captures[0].Interface = "" }, "captures[0].interface", "required"},
		{"end before start", func(r *Run) { r.Captures[0].End = r.Captures[0].Start.Add(-1) }, "captures[0].end", "before start"},
	})
}

func TestSmokeRunFailedCaptures(t *testing.T) {
	linkStats := func(r *Run) {
		r.Smoke = append(r.Smoke, SmokeCheck{Name: "link-stats", Detail: "ip -s -j link failed", Error: "exit status 1"})
	}
	checkChanges(t, "g0a-smoke", []change{
		{"run failed", func(r *Run) { r.Smoke[0].OK, r.Smoke[0].Error, r.Captures = false, "tcpdump did not start", nil }, "", ""},
		{"link-stats failed", func(r *Run) { linkStats(r); r.Captures[0].TxDropped = nil }, "", ""},
		{"run and link-stats ok", func(r *Run) { r.Captures[0].TxDropped = nil }, "captures[0].txDropped", "required"},
		{"link-stats failed, bad txDropped", func(r *Run) { linkStats(r); r.Captures[0].TxDropped.After = -1 }, "captures[0].txDropped.after", "before"},
	})
}

func TestCaptureStop(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"SIGKILL", func(r *Run) { r.Captures[0].Stop.Signal = "SIGKILL" }, "captures[0].stop.signal", "not one of"},
		{"SIGINT without time", func(r *Run) { r.Captures[0].Stop.At = nil }, "captures[0].stop.at", "required"},
		{"none with time", func(r *Run) { r.Captures[0].Stop.Signal = "none" }, "captures[0].stop.at", "none"},
		{"none", func(r *Run) { r.Captures[0].Stop.Signal, r.Captures[0].Stop.At = "none", nil; settle(r) }, "", ""},
		{"before start", func(r *Run) { r.Captures[0].Stop.At = new(r.Captures[0].Start.Add(-1)) }, "captures[0].stop.at", "before start"},
		{"at start", func(r *Run) { r.Captures[0].Stop.At = new(r.Captures[0].Start); settle(r) }, "", ""},
		{"after end", func(r *Run) { r.Captures[0].Stop.At = new(r.Captures[0].End.Add(1)) }, "captures[0].stop.at", "after end"},
		{"at end", func(r *Run) { r.Captures[0].Stop.At = new(r.Captures[0].End) }, "", ""},
	})
}

func TestCaptureImmediateMode(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"off", func(r *Run) { r.Captures[0].ImmediateMode = false }, "captures[0].immediateMode", "--immediate-mode"},
	})
}

func TestCaptureLastPacket(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"before start", func(r *Run) { r.Captures[0].LastPacketAt = new(r.Captures[0].Start.Add(-time.Millisecond)) }, "captures[0].lastPacketAt", "before"},
		{"no packets", func(r *Run) { r.Captures[0].LastPacketAt = nil; settle(r) }, "", ""},
		{"after end", func(r *Run) { r.Captures[0].LastPacketAt = new(r.Captures[0].End.Add(time.Millisecond)) }, "captures[0].lastPacketAt", "after end"},
	})
}

func TestTxDropped(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"podman without", func(r *Run) { r.Captures[0].TxDropped = nil }, "captures[0].txDropped", "required"},
		{"after below before", func(r *Run) { r.Captures[0].TxDropped.After = r.Captures[0].TxDropped.Before - 1 }, "captures[0].txDropped.after", "before"},
		{"stats kind", func(r *Run) { r.Captures[0].TxDropped.Stats = r.Captures[0].PCAP }, "captures[0].txDropped.stats", "want link-stats"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"g0b with", func(r *Run) { r.Captures[0].TxDropped = fixture(t, "g0a-baseline").Captures[0].TxDropped }, "captures[0].txDropped", "G0a"},
	})
}

// endToEnd returns the end-to-end loss of the first direction.
func endToEnd(r *Run) *LossResult { return &r.Directions[0].Loss.EndToEnd }

func TestLossUnestimable(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"lost", func(r *Run) { r.Directions[0].Loss.SenderToRelay.Lost = 3 }, "directions[0].loss.senderToRelay.lost", "unestimable"},
		{"receiver", func(r *Run) {
			r.Directions[0].Loss.SenderToRelay.Receiver = endToEnd(r).Receiver
		}, "directions[0].loss.senderToRelay.receiver", "unestimable"},
		{"segments", func(r *Run) { r.Directions[0].Loss.SenderToRelay.Segments = 1 }, "directions[0].loss.senderToRelay.segments", "unestimable"},
		{"receiverOnly", func(r *Run) { r.Directions[0].Loss.SenderToRelay.ReceiverOnly = true }, "directions[0].loss.senderToRelay.receiverOnly", "unestimable"},
		{"gap", func(r *Run) { r.Directions[0].Loss.SenderToRelay.Gap = 1 }, "directions[0].loss.senderToRelay.gap", "unestimable"},
		{"sender", func(r *Run) { r.Directions[0].Loss.SenderToRelay.Sender = endToEnd(r).Sender }, "directions[0].loss.senderToRelay.sender", "unestimable"},
	})
}

func TestLossNeedsReceiver(t *testing.T) {
	// A relay that drops 100 packets and forges 100 in their place leaves
	// lost at 0; only receiver.conflicts shows it, so it cannot be left out.
	checkChanges(t, "g0a-baseline", []change{
		{"no receiver", func(r *Run) { endToEnd(r).Lost, endToEnd(r).Receiver = 0, nil }, "directions[0].loss.endToEnd", "receiver is required"},
	})
}

func TestLossReceiverOnly(t *testing.T) {
	recvOnly := func(r *Run) *LossResult { return &r.Directions[0].Loss.EndToEnd }
	checkChanges(t, "g0b-baseline", []change{
		{"valid", func(r *Run) {}, "", ""},
		{"lost", func(r *Run) { recvOnly(r).Lost = 1 }, "directions[0].loss.endToEnd.lost", "receiverOnly"},
		{"denominator", func(r *Run) { recvOnly(r).Denominator = 1 }, "directions[0].loss.endToEnd.denominator", "receiverOnly"},
		{"extra", func(r *Run) { recvOnly(r).Extra = 1 }, "directions[0].loss.endToEnd.extra", "receiverOnly"},
		{"sender", func(r *Run) { recvOnly(r).Sender = recvOnly(r).Receiver }, "directions[0].loss.endToEnd.sender", "receiverOnly"},
		{"no receiver", func(r *Run) { recvOnly(r).Receiver = nil }, "directions[0].loss.endToEnd", "receiver is required"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"gap with sender", func(r *Run) { endToEnd(r).Gap = 2 }, "directions[0].loss.endToEnd.gap", "receiverOnly"},
		{"no sender", func(r *Run) { endToEnd(r).Sender = nil }, "directions[0].loss.endToEnd.sender", "required"},
		{"lost over denominator", func(r *Run) { endToEnd(r).Lost = endToEnd(r).Denominator + 1 }, "directions[0].loss.endToEnd.lost", "denominator"},
		{"negative", func(r *Run) { endToEnd(r).Receiver.Duplicates = -1 }, "directions[0].loss.endToEnd.receiver.duplicates", "negative"},
		{"negative lost", func(r *Run) { endToEnd(r).Lost = -1 }, "directions[0].loss.endToEnd.lost", "negative"},
	})
}

func TestLossConflicts(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"sender conflicts", func(r *Run) { endToEnd(r).Sender.Conflicts = 50 }, "directions[0].loss.endToEnd.sender.conflicts", "unestimable"},
		{"one sender conflict", func(r *Run) { endToEnd(r).Sender.Conflicts = 1 }, "directions[0].loss.endToEnd.sender.conflicts", "unestimable"},
		{"receiver conflicts", func(r *Run) { endToEnd(r).Receiver.Conflicts = 100 }, "", ""},
		{"sender duplicates", func(r *Run) { endToEnd(r).Sender.Packets, endToEnd(r).Sender.Duplicates = 3004, 4 }, "directions[0].loss.endToEnd.sender.duplicates", "unestimable"},
		{"one sender duplicate", func(r *Run) { endToEnd(r).Sender.Packets, endToEnd(r).Sender.Duplicates = 3001, 1 }, "directions[0].loss.endToEnd.sender.duplicates", "unestimable"},
		// The fixture's receiver already has one.
		{"receiver duplicates", func(r *Run) { endToEnd(r).Receiver.Packets, endToEnd(r).Receiver.Duplicates = 3003, 5 }, "", ""},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"receiver-only conflicts", func(r *Run) { endToEnd(r).Receiver.Conflicts = 1 }, "directions[0].loss.endToEnd.receiver.conflicts", "unestimable"},
	})
}

func TestLossCounts(t *testing.T) {
	e := "directions[0].loss.endToEnd"
	empty := LossResult{Sender: &Side{}, Receiver: &Side{}}
	// The fixture lost 2 of 3000, and the receiver has 2999 packets, one a duplicate.
	checkChanges(t, "g0a-baseline", []change{
		{"denominator over the sender", func(r *Run) { endToEnd(r).Sender.Packets = 2990 }, e + ".denominator", "2990 distinct"},
		{"denominator under the sender", func(r *Run) { endToEnd(r).Sender.Packets = 3010 }, e + ".denominator", "3010 distinct"},
		{"sender duplicates over packets", func(r *Run) { endToEnd(r).Sender.Duplicates = 3001 }, e + ".sender.duplicates", "over the 3000"},
		{"sender reordered", func(r *Run) { endToEnd(r).Sender.Reordered = 3001 }, e + ".sender.reordered", "over the 3000"},
		{"sender all reordered", func(r *Run) { endToEnd(r).Sender.Reordered = 3000 }, "", ""},
		{"duplicates over packets", func(r *Run) { endToEnd(r).Receiver.Duplicates = 3000 }, e + ".receiver.duplicates", "over the 2999"},
		{"reordered", func(r *Run) { endToEnd(r).Receiver.Reordered = 2999 }, e + ".receiver.reordered", "over the 2998"},
		{"all reordered", func(r *Run) { endToEnd(r).Receiver.Reordered = 2998 }, "", ""},
		{"extra", func(r *Run) { endToEnd(r).Lost, endToEnd(r).Extra = 3000, 2999 }, e + ".extra", "over the receiver's 2998"},
		{"all extra", func(r *Run) { endToEnd(r).Lost, endToEnd(r).Extra = 3000, 2998 }, "", ""},
		{"receiver conflicts", func(r *Run) { endToEnd(r).Receiver.Conflicts = 2999 }, e + ".receiver.conflicts", "over the receiver's 2998"},
		{"no segments", func(r *Run) { endToEnd(r).Segments = 0 }, e + ".segments", "both are 0"},
		{"segments without packets", func(r *Run) { *endToEnd(r) = empty; endToEnd(r).Segments = 1 }, e + ".segments", "both are 0"},
		{"no packets", func(r *Run) { *endToEnd(r) = empty }, "", ""},
		{"segments over the denominator", func(r *Run) { endToEnd(r).Segments = 3001 }, e + ".segments", "1 to the denominator"},
		{"a segment per packet", func(r *Run) { endToEnd(r).Segments = 3000 }, "", ""},
		{"receiver short by one", func(r *Run) { endToEnd(r).Receiver.Packets = 2998 }, e + ".receiver.packets", "leaves 2997 distinct packets"},
		{"receiver short by an extra", func(r *Run) { endToEnd(r).Extra = 1 }, e + ".receiver.packets", "leaves 2998 distinct packets"},
		{"receiver empty, none lost", func(r *Run) { endToEnd(r).Lost, endToEnd(r).Receiver = 0, &Side{} }, e + ".receiver.packets", "leaves 0 distinct packets"},
		{"receiver with conflicting copies", func(r *Run) { endToEnd(r).Receiver.Packets, endToEnd(r).Receiver.Conflicts = 3002, 3 }, "", ""},
	})
	// The fixture has one segment of 2999 packets and no sender capture.
	checkChanges(t, "g0b-baseline", []change{
		{"receiver only, no segments", func(r *Run) { endToEnd(r).Segments = 0 }, e + ".segments", "want 1 to"},
		{"receiver only, a segment per packet", func(r *Run) { endToEnd(r).Segments = 2999 }, "", ""},
		{"receiver only, more segments than packets", func(r *Run) { endToEnd(r).Segments = 3000 }, e + ".segments", "2999 distinct"},
		{"receiver only, a segment per packet and a duplicate", func(r *Run) { endToEnd(r).Receiver.Duplicates = 1; endToEnd(r).Segments = 2999 }, e + ".segments", "2998 distinct"},
		{"receiver only, no packets", func(r *Run) { endToEnd(r).Receiver = &Side{} }, e + ".receiver.packets", "at least one packet"},
	})
}

func TestDirections(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"twice", func(r *Run) { r.Directions[1] = r.Directions[0] }, "directions[1]", "twice"},
		{"from not a UA", func(r *Run) { r.Directions[0].From = "ua-z" }, "directions[0].from", "uas"},
		{"to itself", func(r *Run) { r.Directions[0].To = r.Directions[0].From }, "directions[0].to", "from"},
		{"unknown call", func(r *Run) { r.Directions[0].CallID = "x" }, "directions[0].callID", "callIDs"},
		{"none", func(r *Run) { r.Directions = nil }, "directions", "required"},
		{"no w0 offset", func(r *Run) { r.Directions[0].FirstRTPOffsetMs = nil }, "", ""},
	})
	checkChanges(t, "g0a-smoke", []change{{"smoke without", func(r *Run) { r.Directions = nil }, "", ""}})
	data := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte(`"firstRTPOffsetMs": null,`), nil, 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "directions[0].firstRTPOffsetMs: missing") {
		t.Errorf("without firstRTPOffsetMs: err = %v", err)
	}
}

func TestOtherSSRCs(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"no packets", func(r *Run) { r.Directions[0].OtherSSRCs[0].Packets = 0 }, "directions[0].otherSSRCs[0].packets", "positive"},
		{"twice", func(r *Run) {
			r.Directions[0].OtherSSRCs = append(r.Directions[0].OtherSSRCs, r.Directions[0].OtherSSRCs[0])
		}, "directions[0].otherSSRCs[1].ssrc", "twice"},
		{"no legs", func(r *Run) { r.Directions[0].OtherSSRCs[0].Legs = nil }, "directions[0].otherSSRCs[0].legs", "at least one"},
		{"endToEnd leg", func(r *Run) { r.Directions[0].OtherSSRCs[0].Legs = []Leg{"endToEnd"} }, "directions[0].otherSSRCs[0].legs[0]", "not one of"},
		{"none", func(r *Run) { r.Directions[0].OtherSSRCs = nil }, "", ""},
	})
}

func TestInjectionInterval(t *testing.T) {
	ms := func(f float64) time.Duration { return time.Duration(f * float64(time.Millisecond)) }
	// shift sets epsilonRelMs and moves the main interval by it.
	shift := func(eps float64) func(r *Run) {
		return func(r *Run) {
			in := &r.Injections[0]
			in.EpsilonRelMs = new(eps)
			in.EMinMain, in.EMaxMain = new(in.EMin.Add(-ms(eps))), new(in.EMax.Add(ms(eps)))
			*in.WidthMs = float64(in.EMaxMain.Sub(*in.EMinMain)) / float64(time.Millisecond)
		}
	}
	checkChanges(t, "g0a-baseline", []change{
		{"eMin after eMax", func(r *Run) {
			in := &r.Injections[0]
			*in.EMin = in.EMax.Add(time.Millisecond)
			in.EMinMain, in.EMaxMain = in.EMin, in.EMax
		}, "injections[0].eMin", "after eMax"},
		{"eMinMain off by 2 us", func(r *Run) {
			in := &r.Injections[0]
			in.EMinMain = new(in.EMin.Add(-2 * time.Microsecond))
			*in.WidthMs += 0.002
		}, "injections[0].eMinMain", "eMin"},
		{"width short by 0.01", func(r *Run) { *r.Injections[0].WidthMs -= 0.01 }, "injections[0].widthMs", "eMaxMain"},
		{"epsilon on G0a", shift(0.43), "injections[0].epsilonRelMs", "VM"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"epsilon 0.43 not applied", func(r *Run) { r.Injections[0].EMinMain = new(*r.Injections[0].EMin) }, "injections[0].eMinMain", "epsilonRelMs"},
		{"no epsilon on a VM", func(r *Run) { shift(0)(r); r.Injections[0].EpsilonRelMs = nil }, "injections[0].epsilonRelMs", "required"},
		{"negative epsilon", shift(-5), "injections[0].epsilonRelMs", "negative"},
		{"inverted main interval", shift(-5), "injections[0].eMinMain", "after eMaxMain"},
		{"negative width", shift(-5), "injections[0].widthMs", "negative"},
		{"epsilon of a reverted VM", shift(69600), "", ""},
		{"epsilon 1e9", shift(1e9), "", ""},
		{"epsilon over 1e9", shift(1e9 + 1), "injections[0].epsilonRelMs", "over 1000000000 ms"},
		{"epsilon 1e13", shift(1e13), "injections[0].epsilonRelMs", "over 1000000000 ms"},
		// The clock's host decides, not the host the fault was injected on.
		{"VM host, lab-host clock", func(r *Run) {
			shift(0)(r)
			r.Injections[0].Clock, r.Injections[0].EpsilonRelMs = "CLOCK_REALTIME@lab-host", nil
		}, "", ""},
		{"lab-host host, VM clock", func(r *Run) { r.Injections[0].Host = "lab-host" }, "", ""},
	})
}

// noBound records that the bounds on the clock of the first injection did
// not intersect.
func noBound(r *Run) {
	in := &r.Injections[0]
	in.EpsilonRelMs, in.EpsilonRelEmpty, in.EMinMain, in.EMaxMain, in.WidthMs = nil, true, nil, nil, nil
}

func TestEpsilonRelEmpty(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"empty", noBound, "", ""},
		{"with a value", func(r *Run) { r.Injections[0].EpsilonRelEmpty = true }, "injections[0].epsilonRelEmpty", "has a value"},
		{"with eMinMain", func(r *Run) { noBound(r); r.Injections[0].EMinMain = r.Injections[0].EMin }, "injections[0].eMinMain", "no bound"},
		{"with eMaxMain", func(r *Run) { noBound(r); r.Injections[0].EMaxMain = r.Injections[0].EMax }, "injections[0].eMaxMain", "no bound"},
		{"with a width", func(r *Run) { noBound(r); r.Injections[0].WidthMs = new(1.25) }, "injections[0].widthMs", "no bound"},
		{"without eMax", func(r *Run) { noBound(r); r.Injections[0].EMax = nil }, "injections[0].eMax", "required"},
		{"neither", func(r *Run) { noBound(r); r.Injections[0].EpsilonRelEmpty = false }, "injections[0].epsilonRelMs", "unless epsilonRelEmpty"},
		{"eMin after eMax", func(r *Run) { noBound(r); *r.Injections[0].EMin = r.Injections[0].EMax.Add(time.Millisecond) }, "injections[0].eMin", "after eMax"},
	})
	checkChanges(t, "g0b-t3-no-stop", []change{{"not observed", noBound, "", ""}})
	checkChanges(t, "g0a-baseline", []change{{"on G0a", noBound, "injections[0].epsilonRelEmpty", "VM"}})
	// Written out, the bound is null or absent, and so is all that needs it.
	data := string(readFile(t, "testdata/g0b-baseline.json"))
	for old, repl := range map[string]string{
		`"epsilonRelMs": 0.43,`:                      `"epsilonRelMs": null, "epsilonRelEmpty": true,`,
		`"eMinMain": "2026-12-05T02:00:29.999695Z",`: `"eMinMain": null,`,
		`"eMaxMain": "2026-12-05T02:00:30.001805Z",`: `"eMaxMain": null,`,
		`"widthMs": 2.11`:                            `"widthMs": null`,
	} {
		if !strings.Contains(data, old) {
			t.Fatalf("g0b-baseline has no %s", old)
		}
		data = strings.Replace(data, old, repl, 1)
	}
	if _, err := Decode(strings.NewReader(data)); err != nil {
		t.Errorf("null epsilonRelMs with epsilonRelEmpty: %v", err)
	}
}

func TestInjectionNotObserved(t *testing.T) {
	checkChanges(t, "g0b-t3-no-stop", []change{
		{"eMax set", func(r *Run) { r.Injections[0].EMax = new(r.End) }, "injections[0].eMax", "observed"},
		{"no reason", func(r *Run) { r.Injections[0].NotObservedReason = "" }, "injections[0].notObservedReason", "required"},
		{"width", func(r *Run) { r.Injections[0].WidthMs = new(1.0) }, "injections[0].widthMs", "observed"},
		{"main eMax", func(r *Run) { r.Injections[0].EMaxMain = new(r.End) }, "injections[0].eMaxMain", "observed"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"observed without eMax", func(r *Run) { r.Injections[0].EMax = nil }, "injections[0].eMax", "required"},
		{"observed with reason", func(r *Run) { r.Injections[0].NotObservedReason = "x" }, "injections[0].notObservedReason", "observed"},
		{"observed without width", func(r *Run) { r.Injections[0].WidthMs = nil }, "injections[0].widthMs", "required"},
		{"observed without eMin", func(r *Run) { r.Injections[0].EMin = nil }, "injections[0].eMin", "required"},
	})
}

func TestInjectionKinds(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"stop-relay without target", func(r *Run) { r.Injections[0].Target = nil }, "injections[0].target", "required"},
		{"api-write with what a stop-relay has", func(r *Run) { r.Injections[0].Kind = "api-write" }, "injections[0].finishedAt", "only for stop-relay"},
	})
	// other makes the injection one of kind k, which has no rule and no counter.
	other := func(k InjectionKind) func(r *Run) {
		return func(r *Run) {
			in := &r.Injections[0]
			in.Kind, in.Rule, in.NFTCounter = k, "", nil
		}
	}
	checkChanges(t, "g0a-baseline", []change{
		{"port-block without rule", func(r *Run) { r.Injections[0].Rule = "" }, "injections[0].rule", "required"},
		{"port-block without counter", func(r *Run) { r.Injections[0].NFTCounter = nil }, "injections[0].nftCounter", "required"},
		{"reboot", func(r *Run) { r.Injections[0].Kind = "reboot" }, "injections[0].kind", "not one of"},
		{"no observer", func(r *Run) { r.Injections[0].Observer = "" }, "injections[0].observer", "required"},
		{"counter down", func(r *Run) { r.Injections[0].NFTCounter.After = r.Injections[0].NFTCounter.Before - 1 }, "injections[0].nftCounter.after", "below"},
		{"no clock name", func(r *Run) { r.Injections[0].Clock = "@g0a-host" }, "injections[0].clock", "<clock>@<host>"},
		{"node-restart", other("node-restart"), "", ""},
		{"api-write", other("api-write"), "", ""},
		{"replayed-srtp", other("replayed-srtp"), "", ""},
		{"wrong-key-srtp", other("wrong-key-srtp"), "", ""},
		{"node-restart with a rule", func(r *Run) { other("node-restart")(r); r.Injections[0].Rule = "x" }, "injections[0].rule", "is only for"},
		{"node-restart with a target", func(r *Run) { other("node-restart")(r); r.Injections[0].Target = &Target{} }, "injections[0].target", "is only for"},
		{"api-write without observer", func(r *Run) { other("api-write")(r); r.Injections[0].Observer = "" }, "injections[0].observer", "required"},
		{"pause without rule", func(r *Run) {
			r.CaseID, r.Variant, r.Outcome.Declared, r.Outcome.DeclaredReasons = "T8", "400ms", "void", []Reason{"declared-limit/gap: 400 ms"}
			r.Outcome.Reasons = r.Outcome.DeclaredReasons
			in := &r.Injections[0]
			in.Kind, in.Rule, in.NFTCounter = "pause", "", nil
		}, "", ""},
	})
}

func TestNftclockTool(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"no hash", func(r *Run) { r.Build.Tools.Nftclock = "" }, "build.tools.nftclock", "required"},
	})
}

func TestFaultInjectionCount(t *testing.T) {
	pre := func(r *Run) {
		p := r.Injections[0]
		p.ID, p.Kind = "pre-block", "pre-block"
		r.Injections = append(r.Injections, p)
	}
	checkChanges(t, "g0a-baseline", []change{
		{"1", pre, "", ""},
		{"2", func(r *Run) { pre(r); r.Events.FaultInjections = 2 }, "events.faultInjections", "pre-block"},
	})
}

func TestIDNamespace(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"injection as file", func(r *Run) { r.Injections[0].ID = r.Files[0].ID }, "injections[0].id", "twice"},
		{"readings kind", func(r *Run) { r.Injections[0].Readings = r.Files[0].ID }, "injections[0].readings", "want observer-readings"},
		{"not started", func(r *Run) { r.NotStarted, r.Directions = []Reason{"precondition/clocksource: tsc"}, nil }, "injections", "notStarted"},
	})
}

// toStopRelay turns g0a-baseline into a valid G0a run of M20 stop-relay.
func toStopRelay(t *testing.T) func(r *Run) {
	return func(r *Run) {
		in := &r.Injections[0]
		in.Kind, in.Observer, in.Rule, in.NFTCounter = "stop-relay", "pidfd-wait", "", nil
		in.Target = fixture(t, "g0b-baseline").Injections[0].Target
		in.FinishedAt = &FinishedAt{Value: *in.EMax, StartedAt: r.Start, Accepted: true}
		in.DiedEvent = new(true)
		r.Variant = "stop-relay"
	}
}

func TestFinishedAt(t *testing.T) {
	stop := toStopRelay(t)
	checkChanges(t, "g0a-baseline", []change{
		{"valid", stop, "", ""},
		{"no finishedAt", func(r *Run) { stop(r); r.Injections[0].FinishedAt = nil }, "injections[0].finishedAt", "required"},
		{"no diedEvent", func(r *Run) { stop(r); r.Injections[0].DiedEvent = nil }, "injections[0].diedEvent", "required"},
		{"accepted exit -1", func(r *Run) { stop(r); r.Injections[0].FinishedAt.ExitCode = -1 }, "injections[0].finishedAt.exitCode", "-1"},
		{"accepted with error", func(r *Run) { stop(r); r.Injections[0].FinishedAt.Error = "OCI runtime error" }, "injections[0].finishedAt.error", "accepted"},
		{"accepted started late", func(r *Run) {
			stop(r)
			f := r.Injections[0].FinishedAt
			f.StartedAt = f.Value.Add(time.Second)
		}, "injections[0].finishedAt.startedAt", "value"},
		{"rejected without reason", func(r *Run) { stop(r); r.Injections[0].FinishedAt.Accepted = false }, "injections[0].finishedAt.reason", "required"},
		{"rejected", func(r *Run) {
			stop(r)
			f := r.Injections[0].FinishedAt
			f.Accepted, f.ExitCode, f.Reason = false, -1, "exit code -1: the container state is unknown"
		}, "", ""},
		{"still running", func(r *Run) {
			stop(r)
			f := r.Injections[0].FinishedAt
			f.Accepted, f.Value, f.Reason = false, time.Time{}, "it still runs"
		}, "", ""},
		{"accepted without a value", func(r *Run) { stop(r); r.Injections[0].FinishedAt.Value = time.Time{} }, "injections[0].finishedAt.value", "required"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"port-block with finishedAt", func(r *Run) {
			r.Injections[0].FinishedAt = &FinishedAt{Value: *r.Injections[0].EMax, StartedAt: r.Start, Accepted: true}
		}, "injections[0].finishedAt", "stop-relay"},
		{"port-block with diedEvent", func(r *Run) { r.Injections[0].DiedEvent = new(false) }, "injections[0].diedEvent", "stop-relay"},
	})
	checkChanges(t, "g0b-baseline", []change{{"g0b without", func(r *Run) { r.Injections[0].FinishedAt = nil }, "", ""}})
}

func TestLab(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"g0b without", func(r *Run) { r.Lab = nil }, "lab", "required"},
		{"host state", func(r *Run) { r.Lab.HostStateSHA256 = "x" }, "lab.hostStateSHA256", "match"},
		{"ruleset kind", func(r *Run) { r.Lab.NFTRuleset = r.Lab.TCQdisc }, "lab.nftRuleset", "want nft-ruleset"},
		{"check kind", func(r *Run) { r.Lab.BridgeNetfilter.Before.File = r.Lab.TCQdisc }, "lab.bridgeNetfilter.before.file", "want bridge-netfilter"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"g0a with", func(r *Run) { r.Lab = fixture(t, "g0b-baseline").Lab }, "lab", "g0b"},
	})
}

// loaded makes c a check with br_netfilter loaded and the global values.
func loaded(c *BridgeNetfilter, iptables int) {
	c.BrNetfilterLoaded, c.Global = true, &NFCall{BridgeNfCallIptables: iptables}
	c.OK = iptables == 0
}

func TestBridgeNetfilterOK(t *testing.T) {
	for _, which := range []string{"before", "after"} {
		check := func(r *Run) *BridgeNetfilter {
			if which == "before" {
				return &r.Lab.BridgeNetfilter.Before
			}
			return r.Lab.BridgeNetfilter.After
		}
		p := "lab.bridgeNetfilter." + which
		checkChanges(t, "g0b-baseline", []change{
			{which + " unloaded ok", func(r *Run) { check(r).OK = false }, p + ".ok", "recomputed"},
			{which + " loaded 1", func(r *Run) { loaded(check(r), 1); check(r).OK = true }, p + ".ok", "recomputed"},
			{which + " flag", func(r *Run) { check(r).Bridges[0].NFCallIptables = 1 }, p + ".ok", "recomputed"},
			{which + " ct", func(r *Run) { check(r).BridgeCtRules = true }, p + ".ok", "recomputed"},
			{which + " no bridges", func(r *Run) { check(r).Bridges = nil }, p + ".bridges", "lab-mgmt"},
			{which + " no lab-mgmt", func(r *Run) { check(r).Bridges = check(r).Bridges[:1] }, p + ".bridges", "lab-mgmt"},
			{which + " loaded without global", func(r *Run) { loaded(check(r), 0); check(r).Global = nil }, p + ".global", "required"},
			{which + " unloaded with global", func(r *Run) { check(r).Global = &NFCall{} }, p + ".global", "not loaded"},
		})
	}
}

func TestBridgeNetfilterBlocks(t *testing.T) {
	ns := []Reason{"precondition/bridge-netfilter: bridge-nf-call-iptables is 1"}
	checkChanges(t, "lab-formal", []change{
		{"not ok", func(r *Run) { loaded(&r.Lab.BridgeNetfilter.Before, 1); r.Lab.BridgeNetfilter.Changed = true }, "notStarted", "precondition/bridge-netfilter"},
		{"not started", func(r *Run) {
			loaded(&r.Lab.BridgeNetfilter.Before, 1)
			r.Lab.BridgeNetfilter.After = nil
			r.NotStarted, *r.Verdict, r.Directions = ns, Verdict{Value: "BLOCKED", Cause: "environment", Reasons: ns}, nil
			r.Captures, r.CaptureHealth, r.Resolved, r.Events.Calls, r.UAs, r.Relays = nil, nil, Resolved{}, 0, nil, nil
			r.NGRequests, r.Events.NGCommands, r.Judgments = nil, 0, nil
			for i := range r.Clocks.Probes {
				r.Clocks.Probes[i].LastReadingAt, r.Clocks.Probes[i].MaxEpsilonMs = nil, nil
			}
		}, "", ""},
		{"unloaded", func(r *Run) {}, "", ""},
		{"reason while ok", func(r *Run) {
			r.Lab.BridgeNetfilter.After = nil
			r.NotStarted, *r.Verdict, r.Directions = ns, Verdict{Value: "BLOCKED", Cause: "environment", Reasons: ns}, nil
		}, "notStarted", "passed"},
	})
}

func TestBridgeNetfilterChanged(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"loaded after", func(r *Run) { loaded(r.Lab.BridgeNetfilter.After, 0) }, "lab.bridgeNetfilter.changed", "recomputed"},
		{"loaded after, changed", func(r *Run) {
			loaded(r.Lab.BridgeNetfilter.After, 0)
			r.Lab.BridgeNetfilter.Changed = true
			n := []Reason{"execution/bridge-netfilter-change: br_netfilter was loaded"}
			r.Outcome.Holds, r.Outcome.NotCounted, r.Outcome.Reasons = false, n, n
		}, "", ""},
		{"only at", func(r *Run) { r.Lab.BridgeNetfilter.Changed = true }, "lab.bridgeNetfilter.changed", "recomputed"},
		{"bridges reordered", func(r *Run) { slices.Reverse(r.Lab.BridgeNetfilter.After.Bridges) }, "", ""},
		{"no after", func(r *Run) { r.Lab.BridgeNetfilter.After = nil }, "lab.bridgeNetfilter.after", "required"},
		{"after before before", func(r *Run) {
			r.Lab.BridgeNetfilter.After.At = r.Lab.BridgeNetfilter.Before.At.Add(-time.Second)
		}, "lab.bridgeNetfilter.after.at", "before"},
		{"before after the end", func(r *Run) { r.Lab.BridgeNetfilter.Before.At = r.End.Add(1) }, "lab.bridgeNetfilter.before.at", "after the end"},
		{"before at the end", func(r *Run) {
			r.Lab.BridgeNetfilter.Before.At, r.Lab.BridgeNetfilter.After.At = r.End, r.End
		}, "", ""},
	})
}

// TestValidateScales grows a list to tens of thousands of entries, which a
// run.json of a few MiB can hold, and fails if Validate scans the list once
// per entry: that takes seconds to minutes where one pass takes a fraction
// of a second. It counts the CPU time of the thread that runs Validate:
// on a loaded host, wall time also counts waits for a CPU, which differ
// from run to run by more than the factor of two the check allows.
func TestValidateScales(t *testing.T) {
	call := func(r *Run, i int) string {
		id := fmt.Sprintf("call-%d@ua-a", i)
		r.Resolved.CallIDs, r.Events.Calls = append(r.Resolved.CallIDs, id), r.Events.Calls+1
		return id
	}
	for _, tc := range []struct {
		name, base string
		n          int
		grow       func(r *Run, i int)
	}{
		{"callIDs and relayPorts", "g0b-baseline", 100000, func(r *Run, i int) {
			p := r.Resolved.RelayPorts[0]
			p.CallID = call(r, i)
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, p)
		}},
		{"otherSSRCs", "g0b-baseline", 100000, func(r *Run, i int) {
			d := &r.Directions[0]
			d.OtherSSRCs = append(d.OtherSSRCs, OtherSSRC{uint32(i), 1, []Leg{"senderToRelay"}})
		}},
		{"smoke checks", "g0a-smoke", 100000, func(r *Run, i int) {
			r.Smoke = append(r.Smoke, SmokeCheck{Name: fmt.Sprintf("check-%d", i), OK: true})
		}},
		{"files", "g0b-baseline", 40000, func(r *Run, i int) {
			f := r.Files[0]
			f.ID, f.Path = ID(fmt.Sprintf("file-%d", i)), RelPath(fmt.Sprintf("more/%d.wav", i))
			r.Files = append(r.Files, f)
		}},
		{"relays and ngRequests", "g0a-baseline", 30000, func(r *Run, i int) {
			p, q := r.Relays[0], r.NGRequests[0]
			p.Name = Name(fmt.Sprintf("relay-%d", i+10))
			q.Relay = string(p.Name)
			r.Relays, r.NGRequests = append(r.Relays, p), append(r.NGRequests, q)
		}},
		{"reasons", "g0b-t3-no-stop", 20000, func(r *Run, i int) {
			reason := Reason(fmt.Sprintf("declared-limit/limit-%d: reached", i))
			r.Outcome.DeclaredReasons, r.Outcome.Reasons = append(r.Outcome.DeclaredReasons, reason), append(r.Outcome.Reasons, reason)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeOf := func(n int) time.Duration {
				r := fixture(t, tc.base)
				for i := range n {
					tc.grow(&r, i)
				}
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				start := threadCPU(t)
				err := r.Validate()
				d := threadCPU(t) - start
				if err != nil {
					t.Fatalf("%d entries: %.300s", n, err.Error())
				}
				return d
			}
			// One pass takes well under a second. A slow machine or the race
			// detector may need more, but ten times the entries then still
			// take about ten times as long, not a hundred. A pair of timings
			// that says otherwise is taken again, twice at most, so that one
			// stall does not fail the test.
			var big, small time.Duration
			for range 3 {
				if big = timeOf(tc.n); big <= time.Second {
					return
				}
				if small = timeOf(tc.n / 10); big <= 20*small {
					return
				}
			}
			t.Errorf("%d entries took %v of CPU time, but %d took %v", tc.n, big, tc.n/10, small)
		})
	}
}

func TestTimesDuringRun(t *testing.T) {
	year := 365 * 24 * time.Hour
	stop := toStopRelay(t)
	checkChanges(t, "g0a-baseline", []change{
		{"capture a minute early", func(r *Run) { r.Captures[0].Start = r.Start.Add(-time.Minute) }, "", ""},
		{"capture 61 s early", func(r *Run) { r.Captures[0].Start = r.Start.Add(-61 * time.Second) }, "captures[0].start", "not within 1m0s"},
		{"capture a year early", func(r *Run) { r.Captures[0].Start = r.Start.Add(-year) }, "captures[0].start", "not within"},
		{"capture end a year late", func(r *Run) { r.Captures[0].End = r.End.Add(year) }, "captures[0].end", "not within"},
		{"promisc in 1970", func(r *Run) { r.Captures[0].Promisc[0].At = time.Unix(0, 0).UTC() }, "captures[0].promisc[0].at", "not within"},
		{"injection a year early", func(r *Run) {
			in := &r.Injections[0]
			for _, p := range []*time.Time{in.EMin, in.EMax, in.EMinMain, in.EMaxMain} {
				*p = p.Add(-year)
			}
		}, "injections[0].eMinMain", "not within"},
		{"finishedAt a year late", func(r *Run) { stop(r); r.Injections[0].FinishedAt.Value = r.End.Add(year) }, "injections[0].finishedAt.value", "not within"},
		{"rejected finishedAt a year late", func(r *Run) {
			stop(r)
			f := r.Injections[0].FinishedAt
			f.Value, f.Accepted, f.Reason = r.End.Add(year), false, "after the end of the run"
		}, "", ""},
	})
	checkChanges(t, "g0b-baseline", []change{
		// A VM's clock may be off by epsilonRelMs; the main interval is
		// widened by it on both sides.
		{"VM clock off by epsilon", func(r *Run) {
			in := &r.Injections[0]
			*in.EpsilonRelMs = 60_000
			*in.EMin, *in.EMax = r.Start.Add(-90*time.Second), r.Start.Add(-90*time.Second+time.Millisecond)
			*in.EMinMain, *in.EMaxMain = in.EMin.Add(-time.Minute), in.EMax.Add(time.Minute)
			*in.WidthMs = 120_001
		}, "", ""},
		{"VM clock off by more", func(r *Run) {
			in := &r.Injections[0]
			*in.EpsilonRelMs = 60_000
			*in.EMin, *in.EMax = r.Start.Add(-181*time.Second), r.Start.Add(-90*time.Second+time.Millisecond)
			*in.EMinMain, *in.EMaxMain = in.EMin.Add(-time.Minute), in.EMax.Add(time.Minute)
			*in.WidthMs = 211_001
		}, "injections[0].eMin", "not within 3m0s"},
	})
}

func TestWidthOverflow(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		// Over 292 years, a time.Duration saturates; 1e300 ms does not fit.
		{"1e300 over 400 years", func(r *Run) {
			in := &r.Injections[0]
			eps := time.Duration(*in.EpsilonRelMs * float64(time.Millisecond))
			lo, hi := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)
			*in.EMin, *in.EMinMain = lo.Add(eps), lo
			*in.EMax, *in.EMaxMain = hi, hi.Add(eps)
			*in.WidthMs = 1e300
		}, "injections[0].widthMs", "is not eMaxMain minus eMinMain"},
		{"1e300", func(r *Run) { *r.Injections[0].WidthMs = 1e300 }, "injections[0].widthMs", "is not eMaxMain minus eMinMain"},
	})
}

func TestCaptureStats(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"none printed", func(r *Run) { r.Captures[0].StatsPrinted, r.Captures[0].KernelDrops = false, nil; settle(r) }, "", ""},
		{"drops not printed", func(r *Run) { r.Captures[0].StatsPrinted = false }, "captures[0].kernelDrops", "statsPrinted is false"},
		{"printed without drops", func(r *Run) { r.Captures[0].KernelDrops = nil }, "captures[0].kernelDrops", "required when statsPrinted"},
	})
	checkChanges(t, "lab-formal", []change{
		{"interface drops not printed", func(r *Run) { r.Captures[0].StatsPrinted, r.Captures[0].KernelDrops = false, nil }, "captures[0].droppedByInterface", "statsPrinted is false"},
	})
}

func TestImageDigests(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("0", 64)
	kamailio := func(r *Run) *Image { return &r.Build.Images[image(r, "kamailio")] }
	checkChanges(t, "g0a-baseline", []change{
		{"repoDigest not a digest", func(r *Run) { kamailio(r).RepoDigest = "not a digest" }, "build.images[2].repoDigest", "match"},
		{"ref without digest", func(r *Run) { kamailio(r).Ref = "x@sha256:" }, "build.images[2].ref", "in lower case pinned by digest"},
		{"upper case tag", func(r *Run) { kamailio(r).Ref = "x:6.1.6-RC1" + digest }, "build.images[2].ref", "in lower case pinned by digest"},
		{"ref sha512", func(r *Run) { kamailio(r).Ref = "x@sha512:" + strings.Repeat("0", 128) }, "build.images[2].ref", "in lower case pinned by digest"},
		{"other digest", func(r *Run) { kamailio(r).RepoDigest = PinnedRef("ghcr.io/kamailio/kamailio-ci" + digest) }, "build.images[2].repoDigest", "digest of ref"},
		{"base without digest", func(r *Run) { r.Build.Images[image(r, "pjsua")].Base = "debian" }, "build.images[0].base", "match"},
		{"base by digest", func(r *Run) { r.Build.Images[image(r, "pjsua")].Base = PinnedRef("debian" + digest) }, "", ""},
	})
}

func TestLossCountsOverflow(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"MaxInt sent, 1 received, none lost", func(r *Run) {
			*endToEnd(r) = LossResult{Denominator: math.MaxInt, Extra: 1, Segments: 1,
				Sender: &Side{Packets: math.MaxInt}, Receiver: &Side{Packets: 1}}
		}, "directions[0].loss.endToEnd.receiver.packets", "under the denominator"},
	})
}

func TestProcessHosts(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"UA on no kernel", func(r *Run) { r.UAs[0].Host = "ua-9" }, "uas[0].host", "not a VM in build.kernels"},
		{"relay on no kernel", func(r *Run) { r.Relays[0].Host = "worker-z" }, "relays[0].host", "not a VM in build.kernels"},
		{"UA on the lab host", func(r *Run) { r.UAs[0].Host = "lab-host" }, "uas[0].host", "not a VM in build.kernels"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"UA on its container", func(r *Run) { r.UAs[0].Host = "ua-a" }, "uas[0].host", "not a host in build.kernels"},
		{"only a CI runner", func(r *Run) {
			r.Build.Kernels[0].Host, r.Build.Kernels[0].Role = "ci-runner", "ci-runner"
			for i := range r.UAs {
				r.UAs[i].Host = "ci-runner"
			}
			r.Relays[0].Host, r.Captures[0].Host = "ci-runner", "ci-runner"
			r.Injections[0].Host, r.Injections[0].Clock = "ci-runner", "CLOCK_REALTIME@ci-runner"
		}, "build.kernels", "needs the g0a-host"},
	})
}

func TestCompactDates(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"snapshot on February 30", func(r *Run) { r.Build.Images[0].AptSnapshot.Debian = "20260230T000000Z" }, "build.images[0].aptSnapshot.debian", "not a date"},
		{"run ID on February 30", func(r *Run) { r.RunID = "20260230T000000Z-1a2b" }, "runID", "not a date"},
	})
}

// Readers that hold JSON numbers as doubles, such as JavaScript and jq,
// round integers over 2^53.
func TestIntegersFitDoubles(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"seed 2^53-1", func(r *Run) { r.Seed.Value = 1<<53 - 1 }, "", ""},
		{"seed 2^53", func(r *Run) { r.Seed.Value = 1 << 53 }, "seed.value", "over 2^53-1"},
		{"start time 2^64-1", func(r *Run) { r.Injections[0].Target.StartTime = math.MaxUint64 }, "injections[0].target.startTime", "over 2^53-1"},
	})
}

// notStarted clears what a smoke fixture did once it started.
func notStarted(r *Run, reasons ...Reason) {
	r.NotStarted, r.Directions, r.Captures, r.CaptureHealth, r.UAs, r.Relays = reasons, nil, nil, nil, nil, nil
	r.Resolved, r.Events.Calls, r.Events.NGCommands, r.NGRequests = Resolved{}, 0, 0, nil
	r.Smoke[0].OK, r.Smoke[0].Error = false, "did not start"
}

func TestNothingRanBeforeStart(t *testing.T) {
	ns := Reason("precondition/clocksource: tsc")
	checkChanges(t, "g0a-smoke", []change{
		{"valid", func(r *Run) { notStarted(r, ns) }, "", ""},
		{"run check ok", func(r *Run) { notStarted(r, ns); r.Smoke[0].OK, r.Smoke[0].Error = true, "" }, "smoke[0].ok", "did not start"},
		{"a call", func(r *Run) { notStarted(r, ns); r.Resolved.CallIDs, r.Events.Calls = []string{"c1"}, 1 }, "events.calls", "did not start"},
		{"a capture", func(r *Run) { c := r.Captures; notStarted(r, ns); r.Captures = c }, "captures", "did not start"},
		{"a reason twice", func(r *Run) { notStarted(r, ns, ns) }, "notStarted[1]", "twice"},
		{"a UA", func(r *Run) { u := r.UAs; notStarted(r, ns); r.UAs = u }, "uas", "did not start"},
		{"a relay", func(r *Run) { p := r.Relays; notStarted(r, ns); r.Relays = p }, "relays", "did not start"},
		{"a relay before the host state", func(r *Run) {
			p := r.Relays
			notStarted(r, "precondition/host-state: the netns has ct rules")
			r.Relays = p
		}, "", ""},
		{"two relays before the host state", func(r *Run) {
			p := r.Relays[0]
			notStarted(r, "precondition/host-state: the netns has ct rules")
			p2 := p
			p2.Name = "relay-2"
			r.Relays = []Process{p, p2}
		}, "relays", "has 2, but the run did not start"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"an NG request", func(r *Run) {
			r.NotStarted, r.Directions, r.Injections, r.Events.FaultInjections = []Reason{ns}, nil, nil, 0
			r.Captures, r.Resolved, r.Events.Calls = nil, Resolved{}, 0
			r.Outcome.Holds, r.Outcome.Reasons, r.Outcome.NotCounted = false, r.NotStarted, r.NotStarted
		}, "ngRequests", "did not start"},
	})
}

func TestFileListAgrees(t *testing.T) {
	const empty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	add := func(r *Run, f File) { r.Files = append(r.Files, f) }
	checkChanges(t, "g0a-baseline", []change{
		{"file and directory", func(r *Run) {
			f := r.Files[0]
			f.ID, f.Path = "inner", f.Path+"/inner"
			add(r, f)
		}, "files[15].path", "files[0] is a file"},
		{"empty file", func(r *Run) { r.Files[0].Bytes, r.Files[0].SHA256 = 0, empty }, "", ""},
		{"empty with a hash", func(r *Run) { r.Files[0].Bytes = 0 }, "files[0].sha256", "not the SHA-256 of no bytes"},
		{"hash of no bytes", func(r *Run) { r.Files[0].SHA256 = empty }, "files[0].bytes", "the SHA-256 of no bytes"},
		{"same hash, other size", func(r *Run) {
			f := r.Files[0]
			f.ID, f.Path, f.Bytes = "copy", "copy.json", f.Bytes+1
			add(r, f)
		}, "files[15].bytes", "files[0] has the same sha256"},
		{"same hash and size", func(r *Run) {
			f := r.Files[0]
			f.ID, f.Path = "copy", "copy.json"
			add(r, f)
		}, "", ""},
		{"long name", func(r *Run) { r.Files[0].Path = RelPath(strings.Repeat("a", 256)) }, "files[0].path", "over 255 bytes"},
		{"name of 255", func(r *Run) { r.Files[0].Path = RelPath(strings.Repeat("a", 255)) }, "", ""},
	})
}

func TestNGCommands(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"none with requests", func(r *Run) { r.Events.NGCommands = 0 }, "events.ngCommands", "is 0, but ngRequests has"},
		{"more than requests", func(r *Run) { r.Events.NGCommands = len(r.NGRequests) + 1 }, "events.ngCommands", "over the"},
		// A retransmission reuses the cookie of its request.
		{"a retransmission", func(r *Run) { r.Events.NGCommands = len(r.NGRequests) - 1 }, "", ""},
		{"no requests", func(r *Run) { r.NGRequests = nil }, "events.ngCommands", "but ngRequests has 0"},
	})
}

func TestG0Calls(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"one direction", func(r *Run) { r.Directions = r.Directions[:1] }, "directions[0]", "is listed, but not ua-b to ua-a"},
		{"no relays", func(r *Run) {
			r.Relays, r.Resolved.RelayPorts, r.NGRequests, r.Events.NGCommands = nil, nil, nil, 0
		}, "relays", "is required for a G0 run with calls"},
		{"no NG requests", func(r *Run) { r.NGRequests, r.Events.NGCommands = nil, 0 }, "ngRequests", "is required for a G0 run with calls"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"no NG requests, a tap's kernel drops", func(r *Run) {
			r.Captures[0].KernelDrops = new(16)
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "ngRequests", "is required for a G0 run with calls"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"run check failed", func(r *Run) {
			r.Smoke[0].OK, r.Smoke[0].Error = false, "exit 1"
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, no drops", func(r *Run) { r.NGRequests, r.Events.NGCommands = nil, 0 }, "ngRequests", "is required for a G0 run with calls"},
		{"no NG requests, kernel drops", func(r *Run) {
			r.Captures[0].KernelDrops = new(16)
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, no statistics", func(r *Run) {
			r.Captures[0].KernelDrops, r.Captures[0].StatsPrinted = nil, false
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, interface drops", func(r *Run) {
			r.Captures[0].DroppedByInterface = new(3)
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, tcpdump exit 1", func(r *Run) {
			r.Captures[0].Stop.ExitCode = 1
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, a pcap cut inside a record", func(r *Run) {
			r.Captures[0].TailComplete = false
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, a pcap with frames cut short", func(r *Run) {
			r.Captures[0].Lost = "has 2 frames cut short"
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
		{"no NG requests, a packet received but not captured", func(r *Run) {
			r.Captures[0].Stderr = Text(strings.Replace(string(r.Captures[0].Stderr), "6012 packets received", "6013 packets received", 1))
			r.NGRequests, r.Events.NGCommands = nil, 0
		}, "", ""},
	})
}

func TestFieldsThatDoNotApply(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"ok check with an error", func(r *Run) { r.Smoke[0].Error = "boom" }, "smoke[0].error", "is set, but ok is true"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"stop-relay with a rule", func(r *Run) { r.Injections[0].Rule = "drop" }, "injections[0].rule", "is only for"},
		{"stop-relay with a counter", func(r *Run) { r.Injections[0].NFTCounter = &NFTCounter{5, 9} }, "injections[0].nftCounter", "is only for"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"unblock with a counter", func(r *Run) { r.Injections[0].Kind = "unblock" }, "injections[0].nftCounter", "is only for"},
	})
}

func TestNamesAndRepeats(t *testing.T) {
	checkChanges(t, "lab-formal", []change{
		{"a verdict reason twice", func(r *Run) {
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: []Reason{"content/x: a", "content/x: a"}}
		}, "verdict.reasons[1]", "twice"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"clock named newline", func(r *Run) { r.Injections[0].Clock = "\n@ua-1" }, "injections[0].clock", "is not <clock>@<host>"},
		{"clock with a space", func(r *Run) { r.Injections[0].Clock = "CLOCK REALTIME@worker-a" }, "injections[0].clock", "is not <clock>@<host>"},
		{"an outcome reason twice", func(r *Run) { r.Outcome.Reasons = []Reason{"content/x: a", "content/x: a"} }, "outcome.reasons[1]", "twice"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"image without a name", func(r *Run) { r.Build.Images[0].Name = "" }, "build.images[0].name", "is required"},
	})
}

// A G0a run directory holds these files besides those of the fixtures.
func TestG0aFileKinds(t *testing.T) {
	for kind, path := range map[FileKind]RelPath{
		"ip-counters":    "capture/snmp-before.txt",
		"tcpdump-exit":   "capture/tcpdump.exit",
		"harness-log":    "g0run.log",
		"image-ids":      "images.txt",
		"exit-status":    "ua-a/out/exit-status",
		"pjsua-stderr":   "ua-a/out/stderr.log",
		"kamailio-check": "logs/kamailio-check.log",
	} {
		r := fixture(t, "g0a-baseline")
		r.Files = append(r.Files, File{ID: "new", Kind: kind, Path: path, SHA256: SHA256(strings.Repeat("1", 64)), Bytes: 1})
		mustValid(t, r)
	}
}

// TestHeldBeforeLab accepts a G0b run that a gate held back before it
// read the lab, with only what the runner had then.
func TestHeldBeforeLab(t *testing.T) {
	base := fixture(t, "g0b-baseline")
	noLab := func(r *Run) {
		r.Lab, r.Clocks, r.Kamailio = nil, nil, nil
		r.Build.Kernels, r.Build.Platform, r.Build.Kubernetes = nil, nil, nil
	}
	held := func(why ...Reason) func(*Run) {
		return func(r *Run) {
			noLab(r)
			r.NotStarted, r.Outcome.Reasons, r.Outcome.NotCounted = why, why, why
		}
	}
	const monitors = "observation-requirement/monitor-ready: steal-time on ua-1: ssh: timeout"
	early := held(monitors)
	cases := []change{
		{"held at its monitors", early, "", ""},
		// The fixture's gates read the lab: boot-files and chrony-convergence.
		{"held after the lab was read", noLab, "lab", "is required in g0b"},
		{"held by a later gate too", held(monitors, "precondition/netem: lm-ua-1 holds a htb qdisc"), "lab", "is required in g0b"},
		{"with clocks", func(r *Run) { c := r.Clocks; early(r); r.Clocks = c }, "clocks", "held back before it read the lab"},
		{"with kernels", func(r *Run) { k := r.Build.Kernels; early(r); r.Build.Kernels = k }, "build.kernels", "held back before it read the lab"},
		{"with kamailio", func(r *Run) { early(r); r.Kamailio = base.Kamailio }, "kamailio", "held back before it read the lab"},
		{"with platform", func(r *Run) { early(r); r.Build.Platform = base.Build.Platform }, "build.platform", "held back before it read the lab"},
		{"with kubernetes", func(r *Run) { early(r); r.Build.Kubernetes = base.Build.Kubernetes }, "build.kubernetes", "held back before it read the lab"},
		{"with judgments", func(r *Run) { early(r); r.Judgments = base.Judgments }, "judgments", "must be empty"},
		{"with injections", func(r *Run) { early(r); r.Injections = base.Injections }, "injections", "must be empty"},
		{"with directions", func(r *Run) { early(r); r.Directions = base.Directions }, "directions", "must be empty"},
		{"with a capture", func(r *Run) { early(r); r.Captures = base.Captures }, "captures[0].host", "is not a host in build.kernels"},
		{"with capture health", func(r *Run) { early(r); r.CaptureHealth = base.CaptureHealth }, "captureHealth", "must be empty"},
		{"with a relay port", func(r *Run) { early(r); r.Resolved.RelayPorts = []RelayPort{{Relay: "relay-1"}} }, "resolved.relayPorts[0].relay", "is not in relays"},
		{"with G0a netfilter", func(r *Run) { early(r); r.G0aBridgeNetfilter = &G0aBridgeNetfilter{} }, "g0aBridgeNetfilter", "is only for G0a runs"},
		{"with jbDelay", func(r *Run) { early(r); r.JBDelay = &JBDelay{} }, "jbDelay", "is only for T2"},
		{"no lab commit", func(r *Run) { early(r); r.Commits.Lab = "" }, "commits.lab", "is required in g0b"},
		{"file ID twice", func(r *Run) { early(r); r.Files[1].ID = r.Files[0].ID }, "files[1].id", "is used twice"},
		{"no image", func(r *Run) { early(r); r.Build.Images = nil }, "build.images", "needs at least one image"},
		{"image without name", func(r *Run) { early(r); r.Build.Images[0].Name = "" }, "build.images[0].name", "is required"},
		{"image twice", func(r *Run) { early(r); r.Build.Images[1] = r.Build.Images[0] }, "build.images[1]", "is listed twice"},
		{"started", func(r *Run) { early(r); r.NotStarted, r.Outcome.NotCounted, r.Outcome.Reasons = nil, nil, nil }, "lab", "is required in g0b"},
	}
	for _, gate := range []string{"lab-build", "needs-revert", "lab-snapshot-state", "clean-start"} {
		cases = append(cases, change{"held at " + gate, held(Reason("precondition/" + gate + ": half done")), "", ""})
	}
	checkChanges(t, "g0b-not-started", cases)
}

// Only a run that applies netem has a netem calibration and qdiscs.
func TestNetemRecords(t *testing.T) {
	none := func(r *Run) { r.Lab.NetemCalibration, r.Lab.TCQdisc = "", "" }
	checkChanges(t, "g0b-baseline", []change{
		{"g0b M20 without netem", none, "", ""},
		{"g0b robustness", func(r *Run) { none(r); r.Purpose = "robustness" }, "lab.netemCalibration", "is required for a run that applies netem"},
		{"qdiscs alone", func(r *Run) { r.Lab.NetemCalibration = "" }, "lab", "has one of netemCalibration and tcQdisc"},
	})
	checkChanges(t, "lab-formal", []change{
		{"lab run without netem", none, "lab.tcQdisc", "is required for a run that applies netem"},
	})
	// T1 drops packets with nft, not netem.
	r := fixture(t, "g0b-baseline")
	none(&r)
	r.CaseID, r.Variant = "T1", "200ms"
	if err := r.Validate(); strings.Contains(fmt.Sprint(err), "netem") {
		t.Errorf("a G0b T1 without netem: %v", err)
	}
	// A robustness run held back before its netem has none.
	r = fixture(t, "g0b-baseline")
	none(&r)
	r.Purpose, r.NotStarted = "robustness", []Reason{"precondition/lab-build: no current build"}
	if err := r.Validate(); strings.Contains(fmt.Sprint(err), "netem") {
		t.Errorf("a robustness run that did not start: %v", err)
	}
	// D11-G1 resets a VM and makes no call.
	r = fixture(t, "lab-formal")
	none(&r)
	r.CaseID, r.UAs = "D11-G1", nil
	if err := r.Validate(); strings.Contains(fmt.Sprint(err), "netem") {
		t.Errorf("a lab run without calls: %v", err)
	}
}

// A G0b run keeps its gates, verdict and readings of the lab as records.
func TestLabRecordKind(t *testing.T) {
	r := fixture(t, "g0b-baseline")
	r.Files = append(r.Files, File{ID: "lab-gates", Kind: "lab-record", Path: "lab/gates.json", SHA256: SHA256(strings.Repeat("1", 64)), Bytes: 1})
	mustValid(t, r)
}

// tcpdump prints "link-type EN10MB (Ethernet)"; gopacket calls it Ethernet.
func TestLinkType(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"gopacket's name", func(r *Run) { r.Captures[0].LinkType = "Ethernet" }, "captures[0].linkType", "match"},
		{"any", func(r *Run) { r.Captures[0].LinkType = "LINUX_SLL2" }, "", ""},
		{"empty", func(r *Run) { r.Captures[0].LinkType = "" }, "captures[0].linkType", "required"},
	})
}

// Each case below once passed with a rule of Validate changed.
func TestRuleBoundaries(t *testing.T) {
	stop := toStopRelay(t)
	checkChanges(t, "g0b-baseline", []change{
		{"main time off by 1 us", func(r *Run) { *r.Injections[0].EMinMain = r.Injections[0].EMinMain.Add(time.Microsecond) }, "", ""},
		{"main time off by 2 us", func(r *Run) { *r.Injections[0].EMinMain = r.Injections[0].EMinMain.Add(2 * time.Microsecond) }, "injections[0].eMinMain", "moved by epsilonRelMs"},
		{"t8-pause for T8 1.5s", func(r *Run) {
			r.CaseID, r.Variant, r.Outcome.Declared = "T8", "1.5s", "void"
			r.Reruns = []Rerun{{"20261205T010000Z-ffff", "t8-pause", []Reason{"declared-limit/x: y"}}}
		}, "reruns[0].category", "only for T8 400ms"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"started as it finished", func(r *Run) { stop(r); r.Injections[0].FinishedAt.StartedAt = r.Injections[0].FinishedAt.Value }, "injections[0].finishedAt.startedAt", "not before value"},
		{"underscore in a name", func(r *Run) { r.UAs[0].Name = "ua_1" }, "uas[0].name", "match"},
		{"run check failed without txDropped", func(r *Run) {
			r.Captures[0].TxDropped, r.CaptureHealth[0].DeliveryNote = nil, ""
			r.Purpose, r.Outcome, r.Smoke, r.Seed, r.OracleSHA256 = "smoke", nil, []SmokeCheck{{Name: "run", Error: "exit 1"}}, nil, ""
		}, "", ""},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"calibration attempt 4", func(r *Run) { toCalibration(r); r.Attempt = 4 }, "", ""},
	})
}

func TestJBDelay(t *testing.T) {
	checkChanges(t, "g0a-t2", []change{
		{"on M20", func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "M20", "stop-relay", "negative" }, "jbDelay", "only for T2"},
		{"outcome", func(r *Run) { r.JBDelay.Outcome = "passed" }, "jbDelay.outcome", "not one of"},
		{"not measured", func(r *Run) { r.JBDelay = &JBDelay{Outcome: "invalid", Reason: "no jitter buffer empty line"} }, "", ""},
	})
}
