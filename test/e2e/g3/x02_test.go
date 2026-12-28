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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestX02(t *testing.T) {
	rtt := func(calls, matched int) string {
		return "call;window_ms;sent;matched;avg_ms;max_ms;duplicates;late;missing;tag\n" +
			strings.Repeat(fmt.Sprintf("1;0;50;%d;1.0;2.0;0;0;0;1\n", matched), calls)
	}
	for _, tc := range []struct {
		name string
		edit func(*X02Step) // of step 50
		rtt  string
		want [4]runjson.JudgmentResult
		run  string // the oracle calls' run.json
	}{
		{"holds", func(*X02Step) {}, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "holds", "holds"}, ""},
		{"SIPp's calls came late", func(s *X02Step) { s.SIPpBefore = 47 }, rtt(48, 50), [4]runjson.JudgmentResult{"void", "holds", "holds", "holds"}, ""},
		{"SIPp's calls ended early", func(s *X02Step) { s.SIPpAfter = 0 }, rtt(48, 50), [4]runjson.JudgmentResult{"void", "holds", "holds", "holds"}, ""},
		{"SIPp broke off", func(s *X02Step) { s.SIPpExit = 255 }, rtt(48, 50), [4]runjson.JudgmentResult{"void", "holds", "void", "holds"}, ""},
		{"SIPp broke off before relay-1 had its calls", func(s *X02Step) { s.SIPpExit, s.During.Sessions = 255, 30 }, rtt(48, 50), [4]runjson.JudgmentResult{"void", "holds", "void", "void"}, ""},
		{"an oracle call fails", func(s *X02Step) { s.OracleExit = 1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "fail", "holds", "holds"}, ""},
		{"the oracle calls do not count", func(s *X02Step) { s.OracleExit = 1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "void", "holds", "holds"},
			`{"judgments": [{"result": "fail"}], "outcome": {"holds": false, "notCounted": ["execution/not-judged: x"]}}`},
		{"an oracle call is void", func(s *X02Step) { s.OracleExit = 1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "void", "holds", "holds"},
			`{"judgments": [{"result": "void"}], "outcome": {"holds": false}}`},
		{"an oracle call's recording does not match", func(s *X02Step) { s.OracleExit = 1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "fail", "holds", "holds"},
			`{"judgments": [{"result": "void", "reasons": ["derivation/clean-match: 1 packets not held"]}], "outcome": {"holds": false}}`},
		// SIPp counts a failed call as ended.
		{"a load call fails", func(s *X02Step) { s.SIPpBefore, s.SIPpAfter, s.SIPpSuccessful, s.SIPpExit = 47, 47, 47, 1 }, rtt(48, 50),
			[4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"a load call is missing", func(s *X02Step) { s.SIPpSuccessful = 47 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"a call without RTP back", func(s *X02Step) { s.SIPpExit = 253 }, rtt(47, 50) + "48;0;50;0;0;0;0;0;50;1\n", [4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"a call without RTP back that SIPp passes", func(*X02Step) {}, rtt(47, 50) + "48;0;50;0;0;0;0;0;50;1\n", [4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"no count of the calls that succeeded", func(s *X02Step) { s.SIPpSuccessful = -1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "void", "holds"}, ""},
		{"no exit status of g0run judge", func(s *X02Step) { s.OracleExit = -1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "void", "holds", "holds"},
			`{"judgments": [], "outcome": {"holds": true}}`},
		{"no look at relay-1", func(s *X02Step) { s.During = nil }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "holds", "void"}, ""},
		{"a load call fails and no look at relay-1", func(s *X02Step) { s.SIPpSuccessful, s.SIPpExit, s.During = 47, 1, nil }, rtt(48, 50),
			[4]runjson.JudgmentResult{"holds", "holds", "fail", "void"}, ""},
		{"the RTT file is empty", func(*X02Step) {}, "", [4]runjson.JudgmentResult{"holds", "holds", "void", "holds"}, ""},
		{"the RTT file has a short row", func(*X02Step) {}, rtt(47, 50) + "48;0;50\n", [4]runjson.JudgmentResult{"holds", "holds", "void", "holds"}, ""},
		{"the RTT file lacks a call", func(*X02Step) {}, rtt(47, 50), [4]runjson.JudgmentResult{"holds", "holds", "void", "holds"}, ""},
		{"a call without RTP back, then the RTT file is cut", func(*X02Step) {}, rtt(1, 0) + "2;0;50", [4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"a load call fails and the RTT file is empty", func(s *X02Step) { s.SIPpSuccessful, s.SIPpExit = 47, 1 }, "", [4]runjson.JudgmentResult{"holds", "holds", "fail", "holds"}, ""},
		{"the oracle calls' run.json is cut", func(s *X02Step) { s.OracleExit = 1 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "void", "holds", "holds"}, `{"judgments": [`},
		{"relay-1's log lacks a call", func(s *X02Step) { s.During.Sessions = 49 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "holds", "void"}, ""},
		{"a load call failed and holds its ports", func(s *X02Step) {
			s.SIPpBefore, s.SIPpAfter, s.SIPpSuccessful, s.SIPpExit, s.During.Sessions = 47, 47, 47, 1, 49
		}, rtt(48, 50),
			[4]runjson.JudgmentResult{"holds", "holds", "fail", "fail"}, ""},
		{"a call elsewhere", func(s *X02Step) { s.During.Sessions, s.During.MediaSockets = 49, 196 }, rtt(48, 50), [4]runjson.JudgmentResult{"holds", "holds", "holds", "fail"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{filepath.Join(dir, "rtt-10.csv"): rtt(8, 50), filepath.Join(dir, "rtt-50.csv"): tc.rtt,
				filepath.Join(dir, "step-50", "run.json"): cmp.Or(tc.run, `{"judgments": [{"result": "fail"}], "outcome": {"holds": false}}`)}
			for _, n := range X02Steps {
				s := X02Step{Total: n, OracleCalls: min(n, 2), During: &X02Ports{Sessions: n, MediaSockets: 4 * n}}
				s.SIPpCalls = n - s.OracleCalls
				s.SIPpBefore, s.SIPpAfter, s.SIPpSuccessful = s.SIPpCalls, s.SIPpCalls, s.SIPpCalls
				if n == 50 {
					tc.edit(&s)
				}
				b, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				files[filepath.Join(dir, fmt.Sprintf("step-%d.json", n))] = string(b)
			}
			labfake.WriteFiles(t, files)
			obs, err := X02(dir)
			if err != nil || len(obs) != len(tc.want) {
				t.Fatalf("X02() = %+v, %v", obs, err)
			}
			for i, o := range obs {
				if o.Result != tc.want[i] {
					t.Errorf("%s = %+v, want %s", o.Kind, o, tc.want[i])
				}
			}
		})
	}
}

// What cannot be judged of a step hides no fail of another step.
func TestX02Unread(t *testing.T) {
	const step1 = `{"total": 1, "oracleCalls": 1, "sippSuccessful": 0, "sippExit": 0, "oracleExit": %d, "during": {"sessions": %d}}`
	const failed = `{"judgments": [{"result": "fail"}], "outcome": {"holds": false}}`
	for _, tc := range []struct{ name, step1, step10, run10, rtt10, want string }{
		{"step 10 is cut", fmt.Sprintf(step1, 0, 0), `{"total": 10, "oracle`, "", "", "void void void fail"},
		{"step 10 is cut, an oracle call failed", fmt.Sprintf(step1, 0, 1), `{"total": 10, "oracle`, failed, "", "void fail void void"},
		{"step 10 lacks how many calls succeeded, and one failed", fmt.Sprintf(step1, 0, 1),
			`{"total": 10, "oracleCalls": 2, "sippCalls": 8, "sippSuccessful": null, "sippExit": 1, "oracleExit": 0}`, "", "", "holds holds fail void"},
		{"step 10 is missing, a call got no RTP back", fmt.Sprintf(step1, 0, 1), "", "",
			"call;window_ms;sent;matched;avg_ms;max_ms;duplicates;late;missing;tag\n1;0;50;0;0;0;0;0;50;1\n", "void void fail void"},
		{"step 10 lacks SIPp's exit status", fmt.Sprintf(step1, 0, 1),
			`{"total": 10, "oracleCalls": 2, "sippCalls": 8, "sippSuccessful": 8, "oracleExit": 0, "during": {"sessions": 10}}`, "", "", "void holds void holds"},
		{"SIPp broke off in step 10", fmt.Sprintf(step1, 1, 1),
			`{"total": 10, "oracleCalls": 2, "sippCalls": 8, "sippSuccessful": 0, "sippExit": 255, "oracleExit": 0, "during": {"sessions": 2}}`, "", "", "void fail void void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "step-1.json"): tc.step1, filepath.Join(dir, "step-10.json"): tc.step10,
				filepath.Join(dir, "step-50.json"):       `{"total": 50, "oracleCalls": 50, "sippSuccessful": 0, "sippExit": 0, "oracleExit": 0, "during": {"sessions": 50}}`,
				filepath.Join(dir, "step-1", "run.json"): failed, filepath.Join(dir, "step-10", "run.json"): tc.run10, filepath.Join(dir, "rtt-10.csv"): tc.rtt10})
			if tc.step10 == "" {
				if err := os.Remove(filepath.Join(dir, "step-10.json")); err != nil {
					t.Fatal(err)
				}
			}
			var r g1.VariantRun
			if err := r.JudgeFiles("X02", dir, dir, X02); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, o := range r.Observations {
				got = append(got, string(o.Result))
			}
			if strings.Join(got, " ") != tc.want || (r.Verdict.Value == "FAIL") != strings.Contains(tc.want, "fail") {
				t.Errorf("X02's run = %+v, %+v; want %s", r.Observations, r.Verdict, tc.want)
			}
		})
	}
}
