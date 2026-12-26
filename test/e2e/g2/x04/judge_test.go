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

package x04

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestJudgeX04(t *testing.T) {
	cleaning := ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}}
	available := ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}}
	prepared := ev{"p1", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}
	early := ev{"p1", 40, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}
	authorized := ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}}
	for _, tc := range []struct {
		name, slices, pre, order string
		record                   []ev
	}{
		{"handed over", twoBlocks, "holds", "holds", []ev{cleaning, available, prepared, authorized}},
		{"prepared early", twoBlocks, "holds", "fail", []ev{cleaning, early, available, authorized}},
		{"one block", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `]}`, "void", "holds", []ev{cleaning, available, prepared, authorized}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, record(tc.record...), nil)
			if err := os.WriteFile(filepath.Join(dir, "slices.json"), []byte(tc.slices), 0o644); err != nil {
				t.Fatal(err)
			}
			// Every step recorded hides neither a void precondition nor a failed order.
			if err := os.WriteFile(filepath.Join(dir, "steps.txt"), []byte(stepsLog(rows(0, 20)...)), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := JudgeX04(dir, "main")
			if err != nil || len(obs) != 10 || obs[0].Kind != "x04-precondition" || string(obs[0].Result) != tc.pre ||
				obs[1].Kind != "x04-order" || string(obs[1].Result) != tc.order || obs[2].Kind != "x04-records" || obs[2].Result != "holds" ||
				obs[3].Kind != "x04-route" || obs[4].Kind != "x04-a-planned-end" || obs[5].Kind != "x04-a-c-isolation" ||
				obs[6].Kind != "x04-crosstalk" || obs[7].Kind != "x04-a-restart-identity" || obs[8].Kind != "x04-b-control" || obs[9].Kind != "x04-a-resume-audio" {
				t.Errorf("JudgeX04() = %+v, %v; want x04-precondition %s, x04-order %s, x04-records holds, x04-route, x04-a-planned-end, x04-a-c-isolation, x04-crosstalk, x04-a-restart-identity, x04-b-control, x04-a-resume-audio",
					obs, err, tc.pre, tc.order)
			}
		})
	}
	// A torn journal voids x04-route and leaves the failed order to show.
	dir := writeRun(t, record(cleaning, early, available, authorized), nil)
	for f, b := range map[string]string{"steps.txt": stepsLog(rows(0, 20)...), "journal-worker-a-c.ng.journal": "torn"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 10 || obs[1].Result != "fail" || obs[3].Result != "void" {
		t.Errorf("JudgeX04() with C's journal torn = %+v, %v; want x04-order fail, x04-route void", obs, err)
	}
	// So does a guard timeout with no heartbeat to judge it by.
	dir = writeRun(t, record(cleaning, early, available, authorized), own("call-c"))
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): stepsLog(rows(0, 20)...), filepath.Join(dir, "guard-c.txt"): "timeout\n",
		filepath.Join(dir, "ua", "c-caller", "steps.jsonl"): `{"id": "invite", "callID": "call-c"}` + "\n"})
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 10 || obs[1].Result != "fail" || obs[3].Result != "void" {
		t.Errorf("JudgeX04() with a guard timeout and no heartbeat = %+v, %v; want x04-order fail, x04-route void", obs, err)
	}
	dir = writeRun(t, record(cleaning, available, prepared, authorized), nil)
	if err := os.WriteFile(filepath.Join(dir, "steps.txt"), []byte(stepsLog(rows(0, 19)...)), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 10 || obs[2].Result != "void" {
		t.Errorf("JudgeX04() without row 20 = %+v, %v; want x04-records void", obs, err)
	}
	// stale-sender places no call c, and C still waits at its end.
	stale := writeRun(t, record(cleaning), nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(stale, "handover.json"): `{"block": "b-1", "new": "c", "old": "` + claimA + `", "oldEpoch": "` + epochA + `"}`,
		filepath.Join(stale, "steps.txt"): stepsLog("0")})
	if obs, err := JudgeX04(stale, "stale-sender"); err != nil || len(obs) != 10 || obs[1].Result != "holds" {
		t.Errorf("JudgeX04() of stale-sender without call c = %+v, %v; want 10 observations, x04-order holds", obs, err)
	}
	// In main C must not wait.
	if obs, err := JudgeX04(stale, "main"); err != nil || obs[1].Result != "void" {
		t.Errorf("JudgeX04() of main without a Prepare of C = %+v, %v; want x04-order void", obs, err)
	}
	// The replay variant does not restart the node.
	if obs, err := JudgeX04(dir, "replay"); err != nil || len(obs) != 7 {
		t.Errorf("JudgeX04() of the replay variant = %+v, %v; want 7 observations", obs, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "handover.json"), []byte(`{"block": "b-1", "call": "call-c"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeX04(dir, "main"); err == nil || !strings.Contains(err.Error(), "names no block or claim") {
		t.Errorf("JudgeX04() with no claim in handover.json = %+v, %v; want an error that names it", obs, err)
	}
	dir = writeRun(t, nil, nil)
	if err := os.Remove(filepath.Join(dir, "handover.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeX04(dir, "main"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("JudgeX04() without handover.json = %+v, %v; want %v", obs, err, fs.ErrNotExist)
	}
}

// TestJudgeX04Missing wants an error for each file that JudgeX04 cannot do
// without.
func TestJudgeX04Missing(t *testing.T) {
	for _, f := range []string{"slices.json", "steps.txt", "claims.json"} {
		t.Run(f, func(t *testing.T) {
			dir := writeRun(t, nil, nil)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): stepsLog(rows(0, 20)...)})
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
			if obs, err := JudgeX04(dir, "main"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("JudgeX04() = %+v, %v; want %v", obs, err, fs.ErrNotExist)
			}
		})
	}
}
