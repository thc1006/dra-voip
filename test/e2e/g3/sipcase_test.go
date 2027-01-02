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
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Each SIP case has its own judge, except NG12, which has M14's. The
// judges void every row of a run without its evidence. NG14 judges its
// refusals as M13 does.
func TestSIPCaseJudges(t *testing.T) {
	for id, want := range map[string]string{
		"M06/long":    "m06-media m06-block",
		"M06/hold":    "m06-resume m06-media m06-block",
		"M08":         "m08-sip m08-delete m08-gone m08-others",
		"M09/change":  "m09-sip m09-ng m09-media m09-query m09-block m09-incarnation",
		"M09/refused": "m09-sip m09-ng m09-media m09-query m09-block m09-incarnation",
		"M09/restart": "m09-sip m09-ng m09-media m09-query m09-block m09-incarnation m09-restart",
		"M09-MVP":     "m09-direction m09-refused m09-ng m09-media m09-block",
		"M13":         "m13-sip m13-ng m13-media m13-query m13-block",
		"M14":         "m14-precondition",
		"M19":         "m19-sip m19-ng m19-media m19-query m19-block m19-gate m19-image",
		"M19/mixed": "m19-sip m19-ng m19-media m19-query m19-block m19-image" +
			" m19-held-sip m19-held-ng m19-held-media m19-held-query m19-held-block m19-held-gate m19-held-image m19-held-loss m19-relays m19-precondition",
		"NG12":               "m14-precondition",
		"NG13":               "ng13-sip ng13-ng ng13-media ng13-block",
		"NG14/cancel":        "ng14-sip ng14-ng ng14-media ng14-query ng14-block",
		"NG15/untracked":     "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image",
		"NG15/controller":    "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-restart",
		"NG15/pod":           "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-restart",
		"NG15/kamailio":      "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-restart",
		"NG15/kamailio-lost": "ng15-undone ng15-media ng15-block ng15-restart",
		"NG15/resend":        "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-resend",
		"NG15/late":          "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-late",
		"NG15/race":          "ng15-sip ng15-ng ng15-media ng15-query ng15-block ng15-gate ng15-image ng15-race",
		"NG15/past-drain":    "ng15-ng ng15-unknown ng15-sip ng15-block ng15-precondition",
		"NG15/rtpengine":     "ng15-ng ng15-unknown ng15-sip ng15-block ng15-precondition",
		"NG15/gate":          "ng15-ng ng15-unknown ng15-sip ng15-block ng15-precondition",
		"NG14/refuse":        "m13-sip m13-ng m13-media m13-query m13-block",
	} {
		kase, variant, _ := strings.Cut(id, "/")
		obs, err := Judges[kase](filepath.Join(t.TempDir(), variant))
		var got []string
		for _, o := range obs {
			got = append(got, o.Kind)
			if o.Result != "void" {
				t.Errorf("%s of an empty directory: %s %s %q, want it void", id, o.Kind, o.Result, o.Reasons)
			}
		}
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s of an empty directory: rows %q, %v; want %s", id, got, err, want)
		}
		// Media is judged with the clocks of the lab's VMs; on kind the UAs share one.
		if strings.Contains(want, "-media") && !strings.Contains(fmt.Sprint(obs), "clock/probe-ua-1.txt") {
			t.Errorf("%s of an empty directory: %+v; want ua-1's clock missing", id, obs)
		}
	}
	if obs, err := Judges["M06"](t.TempDir()); err == nil || len(obs) > 0 {
		t.Errorf("M06 of a directory that no variant is named after: %+v, %v; want an error", obs, err)
	}
}

// The variants of NG15 with the same rows differ in the evidence they want.
func TestNG15Judges(t *testing.T) {
	for variant, want := range map[string]string{
		"node":       "the layer's Pod is the one from before the restart",
		"controller": "the layer's Pod is the one from before the restart",
		"pod":        "the relay's Pod was not deleted during the call",
		"kamailio":   "the Pod of Kamailio is not the one from before the restart",
		"gate":       "kill.json",
		"rtpengine":  "kill.json",
		"past-drain": "fault-hits.log",
	} {
		dir := filepath.Join(t.TempDir(), variant)
		if err := os.MkdirAll(filepath.Join(dir, "restart"), 0o755); err != nil {
			t.Fatal(err)
		}
		for f, s := range map[string]string{"before.json": `{"items": [{}]}`, "after.json": `{"items": [{}]}`, "deleted-at.txt": "1"} {
			if err := os.WriteFile(filepath.Join(dir, "restart", f), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := Judges["NG15"](dir)
		if err != nil || !strings.Contains(fmt.Sprint(obs[len(obs)-1].Reasons), want) {
			t.Errorf("%s: %+v, %v; want a reason with %q", variant, obs, err, want)
		}
	}
}

// A formal run of M05, M06, M08, M09, M09-MVP, M12, M13, M14, M19, NG12 to NG15
// or X04 counts only under netem, and a check that has netem is held to it. No
// other case is, and run.json lists the netem records of a run that has them.
func TestRunnerNetem(t *testing.T) {
	ab, second := []string{"ua-a:4000", "ua-b:4000"}, []string{"ua-a:4100", "ua-b:4100"}
	abcd := slices.Concat(ab, []string{"ua-c:4000", "ua-d:4000"})
	uasOf := map[string][]string{"M12/replay": slices.Concat(ab, second), "X04/main": slices.Concat(abcd, second), "X04/stale-sender": abcd}
	for _, tc := range []struct {
		name, id string // CASE, or CASE/VARIANT
		purpose  runjson.Purpose
		netem    bool   // the driver leaves its records
		off      string // what the check of them finds
		result   runjson.JudgmentResult
		want     string
		row      bool
	}{
		{"formal under netem", "M13", "formal", true, "", "holds", "PASS", true},
		{"formal without netem", "M13", "formal", false, "", "holds", "INVALID", true},
		{"M12 under netem", "M12/replay", "formal", true, "", "holds", "PASS", true},
		{"M12 without netem", "M12/replay", "formal", false, "", "holds", "INVALID", true},
		{"M12 check without netem", "M12/replay", "check", false, "", "holds", "PASS", false},
		{"X04 under netem", "X04/main", "formal", true, "", "holds", "PASS", true},
		{"X04 without netem", "X04/main", "formal", false, "", "holds", "INVALID", true},
		{"an X04 violation without netem", "X04/main", "formal", false, "", "fail", "FAIL", true},
		{"X04 without call c", "X04/stale-sender", "formal", true, "", "holds", "PASS", true},
		{"M06 without netem", "M06", "formal", false, "", "holds", "INVALID", true},
		{"M08 without netem", "M08", "formal", false, "", "holds", "INVALID", true},
		{"M09-MVP without netem", "M09-MVP", "formal", false, "", "holds", "INVALID", true},
		{"M14 without netem", "M14", "formal", false, "", "holds", "INVALID", true},
		{"NG12 without netem", "NG12", "formal", false, "", "holds", "INVALID", true},
		{"M05 under netem", "M05", "formal", true, "", "holds", "PASS", true},
		{"M05 without netem", "M05", "formal", false, "", "holds", "INVALID", true},
		{"NG13 without netem", "NG13", "formal", false, "", "holds", "INVALID", true},
		{"M09 without netem", "M09", "formal", false, "", "holds", "INVALID", true},
		{"M19 without netem", "M19", "formal", false, "", "holds", "INVALID", true},
		{"NG14 without netem", "NG14", "formal", false, "", "holds", "INVALID", true},
		{"NG15 without netem", "NG15", "formal", false, "", "holds", "INVALID", true},
		{"formal under another netem", "NG13", "formal", true, "off", "holds", "INVALID", true},
		{"a violation without netem", "M13", "formal", false, "", "fail", "FAIL", true},
		{"check without netem", "M13", "check", false, "", "holds", "PASS", false},
		{"check under netem", "M13", "check", true, "", "holds", "PASS", true},
		{"check under another netem", "M13", "check", true, "off", "holds", "INVALID", true},
		{"another case", "T00", "formal", false, "", "holds", "PASS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, variant, _ := strings.Cut(tc.id, "/")
			variant = cmp.Or(variant, "one")
			root, dir := t.TempDir(), filepath.Join(t.TempDir(), id)
			c := fakeCase(t, root)
			driver := "#!/bin/sh\n[ -z \"$NETEM\" ] || { mkdir -p \"$1/lab/netem\" && echo '{}' | tee \"$1/lab/netem/calibration.json\" >\"$1/lab/netem/tc-qdisc.json\"; }\n"
			if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
				t.Fatal(err)
			}
			c.ID, c.Variants = id, []Variant{{Name: variant}}
			if tc.netem {
				c.Variants[0].Env = []string{"NETEM=1"}
			}
			oldJudge, oldChecks := Judges[id], netemChecks
			t.Cleanup(func() { Judges[id], netemChecks = oldJudge, oldChecks })
			Judges[id] = func(string) ([]g1.Observation, error) {
				o := g1.Observation{Kind: "call", Result: tc.result}
				if tc.result != "holds" {
					o.Reasons = []runjson.Reason{"acceptance-limit/call: silent"}
				}
				return []g1.Observation{o}, nil
			}
			netemChecks = func(d string, uas []string) []runjson.Reason {
				want, ok := uasOf[tc.id]
				if !ok {
					want = []string{"ua-a", "ua-b"}
				}
				if d != filepath.Join(dir, variant) || !slices.Equal(uas, want) {
					t.Errorf("checked the netem of %q in %s, want %q", uas, d, want)
				}
				if !exists(d, "lab", "netem", "calibration.json") {
					return []runjson.Reason{"execution/netem: no record"}
				}
				if tc.off != "" {
					return []runjson.Reason{"execution/netem: another"}
				}
				return nil
			}
			a := g1.Attempt{CaseID: id, Series: 1, Attempt: 1, Variants: []string{variant}, Purpose: tc.purpose, Environment: "lab"}
			if tc.purpose == "formal" {
				a.Role = "formal"
			}
			if _, err := (&Runner{Root: root, Head: "c0ffee", Look: recordAll}).Run(t.Context(), c, a, 5, dir); err != nil {
				t.Fatal(err)
			}
			r := readRun(t, filepath.Join(dir, variant, "run.json"))
			row := slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return strings.HasSuffix(o.Kind, "-netem") })
			if string(r.Verdict.Value) != tc.want || row != tc.row {
				t.Errorf("verdict %s %q, a netem row %v; want %s, %v", r.Verdict.Value, r.Verdict.Reasons, row, tc.want, tc.row)
			}
			var listed []string
			for _, f := range r.Files {
				if strings.HasPrefix(string(f.Path), "lab/netem/") {
					listed = append(listed, fmt.Sprintf("%s %s %s", f.ID, f.Kind, f.Path))
				}
			}
			var want []string
			if tc.netem {
				want = []string{"netem-calibration netem-calibration lab/netem/calibration.json", "tc-qdisc tc-qdisc lab/netem/tc-qdisc.json"}
			}
			if !slices.Equal(listed, want) {
				t.Errorf("run.json lists %q, want %q", listed, want)
			}
			if again, err := Rejudge(id, filepath.Join(dir, variant)); err != nil || string(again.Verdict.Value) != tc.want {
				t.Errorf("judged again: %+v, %v; want %s", again.Verdict, err, tc.want)
			}
		})
	}
}
