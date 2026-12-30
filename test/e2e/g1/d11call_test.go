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
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// The snapshots of callRun's call.
const (
	callAuthorities = `{"kind": "List", "items": [{"kind": "SetAuthority"}]}`
	callTerms       = `{"kind": "List", "items": [{"kind": "ControlTerm"}]}`
)

// callRun writes the run of fixture, a testdata file of runjson, as call 1
// in a new directory, by an approved oracle, after change, with the
// snapshots g2_call takes after the call.
func callRun(t *testing.T, fixture string, change func(*runjson.Run)) string {
	t.Helper()
	raw := t.TempDir()
	dir := filepath.Join(raw, "call-1")
	b, err := os.ReadFile(filepath.Join("..", "..", "media", "runjson", "testdata", fixture))
	if err := errors.Join(err, os.Mkdir(dir, 0o755), os.WriteFile(filepath.Join(dir, "run.json"), b, 0o644),
		os.WriteFile(filepath.Join(raw, "call-1-setauthorities.json"), []byte(callAuthorities), 0o644),
		os.WriteFile(filepath.Join(raw, "call-1-controlterms.json"), []byte(callTerms), 0o644)); err != nil {
		t.Fatal(err)
	}
	r, err := readRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.OracleSHA256 = runjson.SHA256(slices.Sorted(maps.Keys(oracle.Approved))[0])
	change(&r)
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	return raw
}

// restore puts back what p holds now when t ends.
func restore[T any](t *testing.T, p *T) {
	old := *p
	t.Cleanup(func() { *p = old })
}

func countedG2() *runjson.G2 {
	n := int64(0)
	return &runjson.G2{WitnessSource: "kamailio", GuardLines: map[string]int64{"G2-FENCED": 0}, Replies403: &n}
}

func TestFirstCallFormal(t *testing.T) {
	restore(t, &judgeFormal)
	why := []runjson.Reason{"content/tone: silence"}
	for _, tc := range []struct {
		name    string
		verdict runjson.Verdict
		err     error
		recErr  error
		want    runjson.JudgmentResult
		reason  string
	}{
		{"passed", runjson.Verdict{Value: "PASS"}, nil, nil, "holds", ""},
		{"failed", runjson.Verdict{Value: "FAIL", Reasons: why}, nil, nil, "fail", "silence"},
		{"invalid", runjson.Verdict{Value: "INVALID", Reasons: why}, nil, nil, "void", "observation-requirement/"},
		{"blocked", runjson.Verdict{Value: "BLOCKED", Reasons: why}, nil, nil, "void", "observation-requirement/"},
		{"passed, the record does not hold", runjson.Verdict{Value: "PASS"}, nil, errors.New("no g2.cfg"), "void", "no g2.cfg"},
		{"failed, the record does not hold", runjson.Verdict{Value: "FAIL", Reasons: why}, nil, errors.New("no g2.cfg"), "fail", "silence"},
		{"not analyzed", runjson.Verdict{Value: "PASS"}, errors.New("no capture"), nil, "void", "no capture"},
	} {
		raw := callRun(t, "lab-formal.json", func(*runjson.Run) {})
		judgeFormal = func(dir string, _ oracle.Params, path []runjson.Judgment, files []runjson.File, g *runjson.G2) (runjson.Run, error) {
			if dir != filepath.Join(raw, "call-1") || len(path) != 0 {
				t.Errorf("%s: judged %s with judgments %+v", tc.name, dir, path)
			}
			// Each ID names a file of the call's directory that holds the snapshot.
			for id, want := range map[runjson.ID]string{g.SetAuthority: callAuthorities, g.ControlTerm: callTerms} {
				i := slices.IndexFunc(files, func(f runjson.File) bool { return f.ID == id && f.Kind == "api-snapshot" })
				if i < 0 {
					t.Fatalf("%s: %q is not in the files %+v", tc.name, id, files)
				}
				if b, err := os.ReadFile(filepath.Join(dir, string(files[i].Path))); string(b) != want {
					t.Errorf("%s: %s holds %q (%v), want %q", tc.name, files[i].Path, b, err, want)
				}
			}
			return runjson.Run{Purpose: "formal", Verdict: &tc.verdict}, tc.err
		}
		rec := countedG2()
		o := FirstCall(raw, rec, tc.recErr)
		if o.Kind != "d11-call-1" || o.Result != tc.want || tc.reason != "" && !strings.Contains(string(o.Reasons[0]), tc.reason) {
			t.Errorf("%s: %+v, want %s for %q", tc.name, o, tc.want, tc.reason)
		}
		// A block that was not quarantined fails the run, whatever call 1 is.
		v := VariantRun{Observations: []Observation{o, BootQuarantined("b0", []v1alpha1.BlockQuarantine{})}}
		if v.JudgeD11(); v.Verdict.Value != "FAIL" {
			t.Errorf("%s: with no quarantine the run is %+v, want FAIL", tc.name, v.Verdict)
		}
		// So does a failed call 1 when call 2 ended before the reset.
		v = VariantRun{Observations: []Observation{o, CallCarried(false, 100, 150)}}
		want := runjson.VerdictValue("INVALID")
		if tc.want == "fail" {
			want = "FAIL"
		}
		if v.JudgeD11(); v.Verdict.Value != want {
			t.Errorf("%s: with call 2 ended the run is %+v, want %s", tc.name, v.Verdict, want)
		}
		if rec.SetAuthority != "" {
			t.Errorf("%s: the run's own G2 record was changed: %+v", tc.name, rec)
		}
	}
}

// Without netem records a run is void for each of its calls.
func TestCallsNetem(t *testing.T) {
	o := CallsNetem(t.TempDir())
	if o.Kind != "d11-netem" || o.Result != "void" || len(o.Reasons) != 2 ||
		!strings.Contains(string(o.Reasons[0]), "call-1: ") || !strings.Contains(string(o.Reasons[1]), "call-2: ") {
		t.Errorf("CallsNetem() of no calls = %+v, want d11-netem void, for call-1 and call-2", o)
	}
	// A failed check still fails the run.
	v := VariantRun{Observations: []Observation{o, BootQuarantined("b0", []v1alpha1.BlockQuarantine{})}}
	if v.JudgeD11(); v.Verdict.Value != "FAIL" {
		t.Errorf("with no quarantine the run is %+v, want FAIL", v.Verdict)
	}
	v = VariantRun{Observations: []Observation{o}}
	if v.JudgeD11(); v.Verdict.Value != "INVALID" {
		t.Errorf("the run is %+v, want INVALID", v.Verdict)
	}
}

// TestFirstCallUncounted: without the guards' counts, run.json needs
// path-kamailio-guards void.
func TestFirstCallUncounted(t *testing.T) {
	restore(t, &judgeFormal)
	var got []runjson.Judgment
	judgeFormal = func(_ string, _ oracle.Params, path []runjson.Judgment, _ []runjson.File, _ *runjson.G2) (runjson.Run, error) {
		got = path
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	FirstCall(callRun(t, "lab-formal.json", func(*runjson.Run) {}), &runjson.G2{WitnessSource: "kamailio"}, nil)
	if len(got) != 1 || got[0].ID != "path-kamailio-guards" || got[0].Result != "void" {
		t.Errorf("judged with %+v, want path-kamailio-guards void", got)
	}
}

// A case's other calls are judged in their own directories, each with the
// snapshots taken after it.
func TestJudgeCallName(t *testing.T) {
	restore(t, &judgeFormal)
	raw := callRun(t, "lab-formal.json", func(*runjson.Run) {})
	for from, to := range map[string]string{"call-1": "call-n2", "call-1-setauthorities.json": "call-n2-setauthorities.json",
		"call-1-controlterms.json": "call-n2-controlterms.json"} {
		if err := os.Rename(filepath.Join(raw, from), filepath.Join(raw, to)); err != nil {
			t.Fatal(err)
		}
	}
	var got string
	judgeFormal = func(dir string, _ oracle.Params, _ []runjson.Judgment, _ []runjson.File, _ *runjson.G2) (runjson.Run, error) {
		got = dir
		return runjson.Run{}, nil
	}
	if _, err := JudgeCall(raw, "call-n2", countedG2()); err != nil || got != filepath.Join(raw, "call-n2") {
		t.Errorf("JudgeCall(call-n2) judged %q, %v", got, err)
	}
}

func TestFirstCallNotJudged(t *testing.T) {
	restore(t, &judgeFormal)
	judgeFormal = func(string, oracle.Params, []runjson.Judgment, []runjson.File, *runjson.G2) (runjson.Run, error) {
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	formal := func(change func(*runjson.Run)) string { return callRun(t, "lab-formal.json", change) }
	noTerms := formal(func(*runjson.Run) {})
	if err := os.Remove(filepath.Join(noTerms, "call-1-controlterms.json")); err != nil {
		t.Fatal(err)
	}
	listing := func(file, list string) string {
		raw := formal(func(*runjson.Run) {})
		if err := os.WriteFile(filepath.Join(raw, file), []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, tc := range []struct {
		name, raw string
		rec       *runjson.G2
		want      string
	}{
		{"no run.json", t.TempDir(), countedG2(), "run.json"},
		{"an oracle not approved", formal(func(r *runjson.Run) { r.OracleSHA256 = runjson.SHA256(strings.Repeat("a", 64)) }), countedG2(), "is not approved"},
		{"no G2 record", formal(func(*runjson.Run) {}), nil, "no G2 record"},
		{"no ControlTerms", noTerms, countedG2(), "controlterms"},
		{"an empty list of SetAuthorities", listing("call-1-setauthorities.json", `{"items":[]}`), countedG2(), "call-1-setauthorities.json: want one or more objects, all of kind SetAuthority"},
		{"an empty list of ControlTerms", listing("call-1-controlterms.json", `{"items":[]}`), countedG2(), "call-1-controlterms.json: want one or more objects, all of kind ControlTerm"},
		{"Pods as SetAuthorities", listing("call-1-setauthorities.json", `{"items":[{"kind":"Pod"}]}`), countedG2(), "all of kind SetAuthority"},
		{"cut ControlTerms", listing("call-1-controlterms.json", `{"items":[{"kind":`), countedG2(), "call-1-controlterms.json: unexpected end of JSON input"},
		{"a file of no bytes", listing("call-1-setauthorities.json", ""), countedG2(), "call-1-setauthorities.json: unexpected end of JSON input"},
		{"not started", callRun(t, "g0b-not-started.json", func(r *runjson.Run) { r.OracleSHA256 = "" }), countedG2(), "did not start"},
	} {
		if o := FirstCall(tc.raw, tc.rec, nil); o.Result != "void" || !strings.Contains(string(o.Reasons[0]), tc.want) {
			t.Errorf("%s: %+v, want void for %q", tc.name, o, tc.want)
		}
	}
}

// A formal call that failed fails without its G2 record or a snapshot too,
// which is then named beside the failure.
func TestFirstCallFailedIncomplete(t *testing.T) {
	restore(t, &judgeFormal)
	judgeFormal = func(string, oracle.Params, []runjson.Judgment, []runjson.File, *runjson.G2) (runjson.Run, error) {
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "FAIL", Reasons: []runjson.Reason{"content/tone: silence"}}}, errors.New("not written")
	}
	for _, tc := range []struct {
		name, file, list string // file gets list, or is removed without one
		rec              *runjson.G2
		want             string
	}{
		{"no G2 record", "", "", nil, "the record of call-1 is not whole: the run has no G2 record"},
		{"no ControlTerms", "call-1-controlterms.json", "", countedG2(), "controlterms"},
		{"no SetAuthorities", "call-1-setauthorities.json", "", countedG2(), "setauthorities"},
		{"an empty list of ControlTerms", "call-1-controlterms.json", `{"items":[]}`, countedG2(), "all of kind ControlTerm"},
		{"cut SetAuthorities", "call-1-setauthorities.json", `{"items":[{"kind":`, countedG2(), "call-1-setauthorities.json: unexpected end of JSON input"},
	} {
		raw := callRun(t, "lab-formal.json", func(*runjson.Run) {})
		var err error
		if tc.list != "" {
			err = os.WriteFile(filepath.Join(raw, tc.file), []byte(tc.list), 0o644)
		} else if tc.file != "" {
			err = os.Remove(filepath.Join(raw, tc.file))
		}
		if err != nil {
			t.Fatal(err)
		}
		o := FirstCall(raw, tc.rec, nil)
		if o.Result != "fail" || !strings.Contains(string(o.Reasons[0]), "silence") || !strings.Contains(string(o.Reasons[len(o.Reasons)-1]), tc.want) {
			t.Errorf("%s: %+v, want fail for its silence, then %q", tc.name, o, tc.want)
		}
	}
	// A verdict from before does not count for a call that is not judged.
	raw := callRun(t, "lab-formal.json", func(r *runjson.Run) {
		r.OracleSHA256 = runjson.SHA256(strings.Repeat("a", 64))
		why := []runjson.Reason{"content/tone: silence"}
		r.Judgments[0].Result, r.Judgments[0].Reasons = "fail", why
		r.Verdict = &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: why}
	})
	if o := FirstCall(raw, countedG2(), nil); o.Result != "void" {
		t.Errorf("with an earlier verdict and an oracle not approved: %+v, want void", o)
	}
	file := filepath.Join(raw, "call-1", "run.json")
	b, err := os.ReadFile(file)
	if err := errors.Join(err, os.WriteFile(file, []byte(strings.Replace(string(b), "content/tone", "tone", 1)), 0o644)); err != nil {
		t.Fatal(err)
	}
	if o := FirstCall(raw, countedG2(), nil); o.Result != "void" {
		t.Errorf("with a run.json that does not validate: %+v, want void", o)
	}
}

func TestPlacedCallNames(t *testing.T) {
	o := PlacedCall("g3-oracle", t.TempDir(), "x-1", nil, nil)
	if o.Kind != "g3-oracle" || o.Result != "void" || !strings.Contains(string(o.Reasons[0]), "x-1 was not judged") {
		t.Errorf("PlacedCall() of no call = %+v, want g3-oracle void, for x-1", o)
	}
}

// A check's outcome declares pass even when its call failed.
func TestFirstCallCheck(t *testing.T) {
	restore(t, &analyzeCall)
	silence, noInput := []runjson.Reason{"content/tone: silence"}, []runjson.Reason{"observation-requirement/input: no samples"}
	for _, tc := range []struct {
		name       string
		result     runjson.JudgmentResult // of its second judgment
		reasons    []runjson.Reason
		notCounted []runjson.Reason
		taint      uint64 // of the lab host after the run
		err        error
		want       runjson.JudgmentResult
	}{
		{name: "holds", result: "holds", want: "holds"},
		{name: "failed", result: "fail", reasons: silence, want: "fail"},
		{name: "void", result: "void", reasons: noInput, want: "void"},
		{name: "not counted", result: "holds", notCounted: []runjson.Reason{"execution/premise: hosts part of the lab's verdict: clock"}, want: "void"},
		{name: "failed, with a kernel taint", result: "fail", reasons: silence, notCounted: []runjson.Reason{"execution/kernel-taint-added: 512"}, taint: 512, want: "fail"},
		{name: "not analyzed", result: "holds", err: errors.New("no capture"), want: "void"},
	} {
		raw := callRun(t, "g0b-baseline.json", func(r *runjson.Run) {
			r.Purpose, r.CaseID, r.Variant, r.Outcome = "check", "M01", "", &runjson.Outcome{Declared: "pass", Holds: true}
		})
		analyzeCall = func(dir string, _ oracle.Params) (baseline.RunResult, error) {
			r, err := readRun(dir)
			if err != nil {
				return baseline.RunResult{}, err
			}
			r.Judgments[1].Result, r.Judgments[1].Reasons = tc.result, tc.reasons
			r.Lab.KernelState.After[0].Tainted, r.Lab.KernelState.TaintAdded = tc.taint, tc.taint != 0
			why := slices.Concat(tc.reasons, tc.notCounted)
			r.Outcome = &runjson.Outcome{Declared: "pass", Reasons: why, Holds: len(why) == 0, NotCounted: tc.notCounted}
			if err := g0a.WriteRunJSON(dir, r); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			return baseline.RunResult{}, tc.err
		}
		if o := FirstCall(raw, nil, nil); o.Result != tc.want {
			t.Errorf("%s: %+v, want %s", tc.name, o, tc.want)
		}
	}
}

// A 403 fails a serving run whose call 2 ended before the reset.
func TestGuardFailsVoidRun(t *testing.T) {
	rec, replies := countedG2(), int64(1)
	rec.Replies403 = &replies
	v := VariantRun{Observations: []Observation{KamailioGuards("d11-kamailio-guards", rec), CallCarried(false, 100, 150)}}
	if v.JudgeD11(); v.Verdict.Value != "FAIL" {
		t.Errorf("the run is %+v, want FAIL", v.Verdict)
	}
}
