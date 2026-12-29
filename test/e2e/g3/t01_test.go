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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// okCall returns the run.json and the lab/verdict.json of a lab m01 call
// that is ok.
func okCall(t *testing.T) (run, verdict []byte) {
	t.Helper()
	return okCallAt(t, time.Date(2026, 12, 17, 3, 47, 41, 0, time.UTC))
}

// okCallAt is okCall for a run that starts at start.
func okCallAt(t *testing.T, start time.Time) (run, verdict []byte) {
	t.Helper()
	run = wholeRun(t, runjson.Run{Environment: "g0b", Start: start,
		CaptureHealth: []runjson.CaptureHealth{wholeBridge(start.Add(60 * time.Second))}})
	r, err := runjson.Decode(bytes.NewReader(run))
	if err != nil {
		t.Fatal(err)
	}
	// testdata/t01-m01 holds lab/verdict.json of a lab m01 call that g0run
	// placed for T01 on the lab.
	b, err := os.ReadFile(filepath.Join("testdata", "t01-m01", "lab", "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	return run, bytes.ReplaceAll(b, []byte("20261217T034741Z-45ec"), []byte(r.RunID))
}

func TestT01(t *testing.T) {
	const ready = `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`
	run, ok := okCall(t)
	// verdict is the lab verdict with edit made to it.
	verdict := func(edit func(v *lab.FinalVerdict)) string {
		var v lab.FinalVerdict
		if err := json.Unmarshal(ok, &v); err != nil {
			t.Fatal(err)
		}
		edit(&v)
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct {
		name, pod, verdict string
		ready, called      runjson.JudgmentResult
	}{
		{"ready", ready, string(ok), "holds", "holds"},
		{"not ready", `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "False"}]}}`, string(ok), "fail", "holds"},
		{"other node", `{"spec": {"nodeName": "worker-b"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`, string(ok), "fail", "holds"},
		{"call fails", ready, verdict(func(v *lab.FinalVerdict) {
			v.OK, v.Parts[1].OK, v.Parts[1].Reasons = false, false, []string{"ua-a call confirmed: no"}
		}), "holds", "fail"},
		{"clock fails", ready, verdict(func(v *lab.FinalVerdict) {
			v.OK, v.Parts[2].OK, v.Parts[2].Reasons = false, false, []string{"environment-assumption/clock-step: chronyd stepped the clock of ua-1"}
		}), "holds", "void"},
		{"call and clock fail", ready, verdict(func(v *lab.FinalVerdict) {
			v.OK, v.Parts[1].OK, v.Parts[1].Reasons = false, false, []string{"ua-a call confirmed: no"}
			v.Parts[2].OK, v.Parts[2].Reasons = false, []string{"environment-assumption/clock-step: chronyd stepped the clock of ua-1"}
		}), "holds", "fail"},
		{"another run's verdict", ready, verdict(func(v *lab.FinalVerdict) { v.RunID = "20261217T000000Z-0000" }), "holds", "void"},
		{"schema 0", ready, verdict(func(v *lab.FinalVerdict) { v.Schema = 0 }), "holds", "void"},
		{"a part missing", ready, verdict(func(v *lab.FinalVerdict) { v.Parts = v.Parts[1:] }), "holds", "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "call", "lab"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, b := range map[string]string{"pod.json": tc.pod, "call/run.json": string(run), "call/lab/verdict.json": tc.verdict} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := T01(dir)
			if err != nil || len(obs) != 2 || obs[0].Kind != "t01-ready" || obs[0].Result != tc.ready || obs[1].Kind != "t01-call" || obs[1].Result != tc.called {
				t.Errorf("T01() = %+v, %v, want t01-ready %s and t01-call %s", obs, err, tc.ready, tc.called)
			}
			if tc.called == "fail" && (len(obs) != 2 || len(obs[1].Reasons) != 1 || !strings.Contains(string(obs[1].Reasons[0]), ": smoke")) {
				t.Errorf("t01-call reasons %+v, want the failed part, smoke", obs)
			}
		})
	}
	const pending = `{"spec": {"nodeName": "worker-a"}}`
	for _, tc := range []struct {
		name      string
		pod       string
		run       []byte
		noVerdict bool
		ready     runjson.JudgmentResult
	}{
		{"another schema", ready, bytes.Replace(run, fmt.Appendf(nil, `"schemaVersion": %d`, runjson.SchemaVersion), []byte(`"schemaVersion": 5`), 1), false, "holds"},
		{"no run.json", ready, nil, false, "holds"},
		{"no run.json, not ready", pending, nil, false, "fail"},
		{"no lab verdict, not ready", pending, run, true, "fail"},
	} {
		dir := t.TempDir()
		files := map[string][]byte{"pod.json": []byte(tc.pod), "call/lab/verdict.json": ok}
		if tc.run != nil {
			files["call/run.json"] = tc.run
		}
		if tc.noVerdict {
			delete(files, "call/lab/verdict.json")
		}
		if err := os.MkdirAll(filepath.Join(dir, "call", "lab"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, b := range files {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := T01(dir)
		if err != nil || len(obs) != 2 || obs[0].Result != tc.ready || obs[1].Result != "void" {
			t.Errorf("T01() with %s = %+v, %v, want t01-ready %s and t01-call void", tc.name, obs, err, tc.ready)
		}
	}
	// t01.sh places no call then, and leaves relay.exit.
	dir := t.TempDir()
	for name, text := range map[string]string{"pod.json": pending, "relay.exit": "1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if obs, err := T01(dir); err != nil || len(obs) != 2 || obs[0].Result != "fail" || obs[1].Result != "fail" {
		t.Errorf("T01() of a relay-1 that never became a candidate = %+v, %v, want both to fail", obs, err)
	}
	if _, err := T01(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("T01() without pod.json = %v, want %v", err, fs.ErrNotExist)
	}
}
