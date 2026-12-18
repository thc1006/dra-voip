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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestT01(t *testing.T) {
	const ready = `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`
	// testdata/t01-m01 holds run.json and lab/verdict.json of a lab m01
	// call that g0run placed for T01 on the lab.
	run, err := os.ReadFile(filepath.Join("testdata", "t01-m01", "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := os.ReadFile(filepath.Join("testdata", "t01-m01", "lab", "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	const runID = "20261217T034741Z-45ec"
	for _, tc := range []struct {
		name, pod, run, verdict string
		ready, called           runjson.JudgmentResult
	}{
		{"ready", ready, string(run), string(ok), "holds", "holds"},
		{"not ready", `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "False"}]}}`, string(run), string(ok), "fail", "holds"},
		{"other node", `{"spec": {"nodeName": "worker-b"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`, string(run), string(ok), "fail", "holds"},
		{"call fails", ready, string(run), `{"schema": 1, "runID": "` + runID + `", "ok": false, "parts": [{"name": "smoke", "ok": false}]}`, "holds", "fail"},
		{"another run's verdict", ready, string(run), `{"schema": 1, "runID": "20261217T000000Z-0000", "ok": true}`, "holds", "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "call", "lab"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, b := range map[string]string{"pod.json": tc.pod, "call/run.json": tc.run, "call/lab/verdict.json": tc.verdict} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := T01(dir)
			if err != nil || len(obs) != 2 || obs[0].Kind != "t01-ready" || obs[0].Result != tc.ready || obs[1].Kind != "t01-call" || obs[1].Result != tc.called {
				t.Errorf("T01() = %+v, %v, want t01-ready %s and t01-call %s", obs, err, tc.ready, tc.called)
			}
			if tc.called == "fail" && (len(obs) != 2 || len(obs[1].Reasons) != 1 || !strings.HasSuffix(string(obs[1].Reasons[0]), ": smoke")) {
				t.Errorf("t01-call reasons %+v, want the failed part, smoke", obs)
			}
		})
	}
	if _, err := T01(t.TempDir()); err == nil {
		t.Error("T01() without pod.json = nil error, want one, which voids the run")
	}
}
