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

package g2

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// formalM01 returns the lab's formal M01 run with an rtcp judgment for
// each result in results, after its two pass judgments.
func formalM01(t *testing.T, results ...runjson.JudgmentResult) runjson.Run {
	t.Helper()
	b, err := os.ReadFile("../runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	var r runjson.Run
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	reasons := map[runjson.JudgmentResult][]runjson.Reason{
		"fail": {"content/rtcp-ssrc: 0x1234 is not the leg's RTP SSRC"},
		"void": {"observation-requirement/rtcp-attr: the callee's SDP has no a=rtcp"},
	}
	for i, res := range results {
		j := r.Judgments[0]
		j.ID, j.Kind, j.Result, j.Reasons = runjson.ID("rtcp-"+string(rune('1'+i))), "rtcp", res, reasons[res]
		j.MaintenanceSensitive = runjson.Sensitive(j)
		r.Judgments = append(r.Judgments, j)
	}
	return r
}

func TestM02(t *testing.T) {
	for _, c := range []struct {
		name    string
		results []runjson.JudgmentResult
		want    runjson.VerdictValue
		reason  runjson.Reason
	}{
		{"holds", []runjson.JudgmentResult{"holds", "holds"}, "PASS", ""},
		{"fail", []runjson.JudgmentResult{"void", "fail"}, "FAIL", "content/rtcp-ssrc: 0x1234 is not the leg's RTP SSRC"},
		{"void", []runjson.JudgmentResult{"holds", "void"}, "INVALID", "observation-requirement/rtcp-attr: the callee's SDP has no a=rtcp"},
		{"none", nil, "INVALID", "observation-requirement/input: the run has no rtcp judgment"},
	} {
		m01 := formalM01(t, c.results...)
		m, err := M02(m01)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if m.CaseID != "M02" || m.RunID != m01.RunID || len(m.Judgments) != len(c.results) {
			t.Errorf("%s: case %s, run %s, %d judgments; want M02, %s, %d", c.name, m.CaseID, m.RunID, len(m.Judgments), m01.RunID, len(c.results))
		}
		if m.Verdict.Value != c.want || c.reason != "" && !slices.Equal(m.Verdict.Reasons, []runjson.Reason{c.reason}) {
			t.Errorf("%s: verdict %+v, want %s with %q", c.name, *m.Verdict, c.want, c.reason)
		}
		if err := m.Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if m01.CaseID != "M01" || len(m01.Judgments) != 2+len(c.results) || m01.Verdict.Value != "PASS" {
			t.Errorf("%s: M02 changed its input: %+v", c.name, m01)
		}
	}
}

// An M01 run that is INVALID for its environment, here its netem,
// gives M02 its verdict, though M02's own judgments hold.
func TestM02InvalidEnvironment(t *testing.T) {
	m01 := formalM01(t, "holds", "holds")
	why := []runjson.Reason{"execution/netem: the delay on ua-1 was 0 ms, want 150 ms"}
	m01.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: why}
	m, err := M02(m01)
	if err != nil {
		t.Fatal(err)
	}
	if want := (runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: why}); !reflect.DeepEqual(*m.Verdict, want) {
		t.Errorf("verdict %+v, want %+v", *m.Verdict, want)
	}
	if err := m.Validate(); err != nil {
		t.Error(err)
	}
	// One for an unknown cause stays M02's own.
	m01.Verdict.Cause = "unknown"
	if m, err := M02(m01); err != nil || m.Verdict.Value != "PASS" {
		t.Errorf("M01 INVALID for an unknown cause: M02 %+v, %v; want PASS", m.Verdict, err)
	}
	// A void of M02's own is named after M01's reasons.
	void := formalM01(t, "holds", "void")
	void.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: why}
	both := append(slices.Clone(why), "observation-requirement/rtcp-attr: the callee's SDP has no a=rtcp")
	if m, err := M02(void); err != nil || !reflect.DeepEqual(*m.Verdict, runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: both}) {
		t.Errorf("M01 INVALID for its netem with a void rtcp judgment: M02 %+v, %v; want INVALID for the environment with %q", m.Verdict, err, both)
	}
	// An RTCP failure fails M02 also in such a run.
	failing := formalM01(t, "holds", "fail")
	failing.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: why}
	if m, err := M02(failing); err != nil || m.Verdict.Value != "FAIL" {
		t.Errorf("M01 INVALID for its netem with an rtcp failure: M02 %+v, %v; want FAIL", m.Verdict, err)
	}
}

func TestM02NotFormal(t *testing.T) {
	r := formalM01(t)
	r.Purpose, r.Verdict = "baseline", nil
	if _, err := M02(r); err == nil {
		t.Error("M02 of a baseline run: no error")
	}
}

// In a run blocked by maintenance, M02 is judged by its own judgments:
// only a missing RTCP stream in the window blocks it too.
func TestM02Blocked(t *testing.T) {
	for _, c := range []struct {
		result runjson.JudgmentResult
		reason runjson.Reason
		want   runjson.VerdictValue
	}{
		{"holds", "", "PASS"},
		{"fail", "content/rtcp-header: version 1", "FAIL"},
		{"fail", "content/rtcp-missing: ua-b to relay-1", "BLOCKED"},
	} {
		b, err := os.ReadFile("../runjson/testdata/lab-formal-blocked.json")
		if err != nil {
			t.Fatal(err)
		}
		var r runjson.Run
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		j := r.Judgments[0]
		j.ID, j.Kind, j.Result, j.Reasons = "rtcp-1", "rtcp", c.result, nil
		if c.reason != "" {
			j.Reasons = []runjson.Reason{c.reason}
		}
		j.MaintenanceSensitive = runjson.Sensitive(j)
		r.Judgments = append(r.Judgments, j)
		m, err := M02(r)
		if err != nil {
			t.Fatal(err)
		}
		if m.Verdict.Value != c.want {
			t.Errorf("rtcp %s %q in a blocked run: %+v, want %s", c.result, c.reason, *m.Verdict, c.want)
		}
		if err := m.Validate(); err != nil {
			t.Errorf("rtcp %s %q in a blocked run: %v", c.result, c.reason, err)
		}
	}
}

func TestM02NotStarted(t *testing.T) {
	r := formalM01(t)
	r.NotStarted = []runjson.Reason{"premise/lab-host: the lab host was not ready"}
	r.Judgments = nil
	r.Verdict = &runjson.Verdict{Value: "BLOCKED", Cause: "environment", Reasons: r.NotStarted}
	m, err := M02(r)
	if err != nil {
		t.Fatal(err)
	}
	if m.CaseID != "M02" || m.Verdict != r.Verdict || len(m.Judgments) != 0 {
		t.Errorf("M02 of a run that did not start: %s %+v with %d judgments, want M02 with %+v", m.CaseID, *m.Verdict, len(m.Judgments), *r.Verdict)
	}
}

// A formal run with a failure that counts and another inside a steal
// window fails, with the window's source among the reasons, as Validate
// asks of a FAIL that a window discounts a failure of.
func TestVerdictFailAndWindow(t *testing.T) {
	r := formalM01(t)
	pass := &r.Judgments[0]
	pass.Result, pass.Reasons = "fail", []runjson.Reason{"content/pass: ua-a does not hear ua-b"}
	from := *pass.EvidenceFrom
	r.Lab.Maintenance = []runjson.Maintenance{{ID: "steal-1", From: from.Add(time.Minute), To: from.Add(61 * time.Second), Source: "steal-time",
		Record: "steal-lab-host", Detail: "steal over 0.10 of the lab host's CPU time between samples about 1 s apart"}}
	r.Judgments = append(r.Judgments, runjson.Judgment{ID: "path-drained", Kind: "path", Result: "fail", Reasons: []runjson.Reason{"content/path-drained: quarantined"},
		Evidence: []runjson.ID{r.Files[0].ID}, EvidenceFrom: pass.EvidenceFrom, EvidenceTo: pass.EvidenceTo})
	runjson.SetWindows(&r)
	r.Verdict = Verdict(r, nil, "judgment")
	if r.Verdict.Value != "FAIL" || !slices.ContainsFunc(r.Verdict.Reasons, func(n runjson.Reason) bool { return strings.HasPrefix(string(n), "maintenance/steal-time: ") }) {
		t.Errorf("verdict %+v, want FAIL with maintenance/steal-time", *r.Verdict)
	}
	if err := r.Validate(); err != nil {
		t.Errorf("Validate() = %v", err)
	}
}
