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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestJudgeX04(t *testing.T) {
	t.Parallel()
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
			// Every step recorded hides neither a void topology nor a failed order.
			if err := os.WriteFile(filepath.Join(dir, "steps.txt"), []byte(stepsLog(rows(0, 20)...)), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := JudgeX04(dir, "main")
			var kinds []string
			for _, o := range obs {
				kinds = append(kinds, o.Kind)
			}
			want := []string{"x04-topology", "x04-order", "x04-records", "x04-route", "x04-a-planned-end", "x04-a-c-isolation", "x04-crosstalk", "x04-refuse-layers",
				"x04-audio-presence", "x04-a-audio", "x04-c-audio", "x04-a-restart-identity", "x04-b-control", "x04-a-resume-audio", "x04-a-hold"}
			if err != nil || !slices.Equal(kinds, want) || string(obs[0].Result) != tc.pre || string(obs[1].Result) != tc.order || obs[2].Result != "holds" {
				t.Errorf("JudgeX04() = %+v, %v; want %q, x04-topology %s, x04-order %s and x04-records holds", obs, err, want, tc.pre, tc.order)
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
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 15 || obs[1].Result != "fail" || obs[3].Result != "void" {
		t.Errorf("JudgeX04() with C's journal torn = %+v, %v; want x04-order fail, x04-route void", obs, err)
	}
	// So does a guard timeout with no heartbeat to judge it by.
	dir = writeRun(t, record(cleaning, early, available, authorized), own("call-c"))
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): stepsLog(rows(0, 20)...), filepath.Join(dir, "guard-c.txt"): "timeout\n",
		filepath.Join(dir, "ua", "c-caller", "steps.jsonl"): `{"id": "invite", "callID": "call-c"}` + "\n"})
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 15 || obs[1].Result != "fail" || obs[3].Result != "void" {
		t.Errorf("JudgeX04() with a guard timeout and no heartbeat = %+v, %v; want x04-order fail, x04-route void", obs, err)
	}
	dir = writeRun(t, record(cleaning, available, prepared, authorized), nil)
	if err := os.WriteFile(filepath.Join(dir, "steps.txt"), []byte(stepsLog(rows(0, 19)...)), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeX04(dir, "main"); err != nil || len(obs) != 15 || obs[2].Result != "void" {
		t.Errorf("JudgeX04() without row 20 = %+v, %v; want x04-records void", obs, err)
	}
	// stale-sender places no call c, and C still waits at its end.
	quarantined := ev{"p1", 30, "block-state", map[string]string{"block": "b-1", "to": "Quarantined"}}
	stale := writeRun(t, record(cleaning, quarantined, ev{"p1", 90, "external-lock", nil}), nil)
	claimOf := func(uid, pod string) string {
		return `{"type": "ADDED", "object": {"metadata": {"uid": "` + uid + `", "namespace": "voip-ns2", "ownerReferences": [{"kind": "Pod", "name": "` + pod + `"}]}}}` + "\n"
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(stale, "handover.json"): `{"block": "b-1", "new": "c", "old": "` + claimA + `", "oldEpoch": "` + epochA + `"}`,
		filepath.Join(stale, "watch-resourceclaims.json"): claimOf("u-b", "relay-b") + claimOf("c", "relay-c"),
		filepath.Join(stale, "steps.txt"):                 time.Unix(0, 80).UTC().Format(time.RFC3339Nano) + " row 20\n"})
	if obs, err := JudgeX04(stale, "stale-sender"); err != nil || len(obs) != 15 || obs[1].Result != "holds" || obs[14].Kind != "x04-stale-quarantine" {
		t.Errorf("JudgeX04() of stale-sender without call c = %+v, %v; want 15 observations, x04-order holds, x04-stale-quarantine last", obs, err)
	}
	for name, files := range map[string]map[string]string{
		"no event after row 20":         {"steps.txt": stepsLog("20")},
		"no row 20":                     {"steps.txt": "1970-01-01T00:00:00Z row 0\n"},
		"no claim of C":                 {"watch-resourceclaims.json": claimOf("u-b", "relay-b")},
		"a claim that is not relay-c's": {"watch-resourceclaims.json": claimOf("c", "relay-b")},
		"another claim of relay-c":      {"watch-resourceclaims.json": claimOf("u-c", "relay-c")},
		"no claim in handover.json":     {"handover.json": `{"block": "b-1"}`},
		"no claim of A":                 {"handover.json": `{"block": "b-1", "new": "c", "oldEpoch": "` + epochA + `"}`},
		"no epoch of A":                 {"handover.json": `{"block": "b-1", "new": "c", "old": "` + claimA + `"}`},
		"an empty node log":             {"node-worker-a-node-1.log": ""},
	} {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(stale)); err != nil {
			t.Fatal(err)
		}
		for f, b := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if obs, err := JudgeX04(dir, "stale-sender"); err != nil || len(obs) != 15 || obs[1].Result != "void" {
			t.Errorf("JudgeX04() of stale-sender with %s = %+v, %v; want x04-order void", name, obs, err)
		} else if name == "no claim in handover.json" && !first(obs[1], "x04-order", "void handover.json names no block or claim") {
			t.Errorf("x04-order with %s = %+v", name, obs[1])
		}
	}
	// In main C must not wait.
	if obs, err := JudgeX04(stale, "main"); err != nil || obs[1].Result != "void" {
		t.Errorf("JudgeX04() of main without a Prepare of C = %+v, %v; want x04-order void", obs, err)
	}
	if obs, err := JudgeX04(dir, "refuse"); err != nil || len(obs) != 14 {
		t.Errorf("JudgeX04() of the refuse variant = %+v, %v; want 14 observations", obs, err)
	}
	// With one block another relay may take it before C, which fails no row.
	window := ev{"p1", 45, "quiet-window", map[string]string{"block": "b-1", "epoch": epochA}}
	other := writeRun(t, record(cleaning, window, available, ev{"p1", 60, "prepare-result", map[string]string{"claim": "d", "cdiID": "dra.voip/endpoint=d"}},
		ev{"p1", 70, "authorize-result", map[string]string{"claim": "d", "result": "OK"}}), nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(other, "slices.json"): `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `]}`})
	for _, variant := range []string{"refuse", "stale-sender"} {
		obs, err := JudgeX04(other, variant)
		if err != nil || obs[0].Result != "void" || slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Result == "fail" }) {
			t.Errorf("JudgeX04() of %s with one block, taken by another claim = %+v, %v; want x04-topology void and no failure", variant, obs, err)
		}
	}
	// The replay variant does not restart the node.
	if obs, err := JudgeX04(dir, "replay"); err != nil || len(obs) != 11 {
		t.Errorf("JudgeX04() of the replay variant = %+v, %v; want 11 observations", obs, err)
	}
	if obs, err := JudgeX04(dir, "hold"); err == nil {
		t.Errorf("JudgeX04() of an unknown variant = %+v, want an error", obs)
	}
}

// TestJudgeX04Stopped judges what a driver that stopped early left. What
// a file still shows fails the run, whatever else is missing.
func TestJudgeX04Stopped(t *testing.T) {
	t.Parallel()
	cleaning, quarantined := cleaningAt(1, 100), event(3, 120, "block-state", `{"block": "b-1", "from": "Cleaning", "to": "Quarantined"}`)
	early := event(1, 90, "prepare-result", `{"claim": "c", "cdiID": "dra.voip/endpoint=c"}`)
	quarantine := []events.Event{cleaning, windowAt(2, 110, epochA), quarantined}
	earlyPrepare := []events.Event{early, cleaningAt(2, 100), event(3, 150, "block-state", `{"block": "b-1", "to": "Available"}`)}
	const bq = `{"type": "ADDED", "object": {"metadata": {"name": "bq-1"}, "spec": {"block": "b-1", "blockState": "Cleaning", "reason": "PlannedEnd"}}}` + "\n"
	fromA := []capture.UDP{udp(115, "10.77.0.21:4000", "10.77.0.11:20001")}
	for _, tc := range []struct {
		name    string
		record  []events.Event
		udps    []capture.UDP
		missing []string
		want    string // the verdict
		kind    string // the observation that fails, or of a file missing
	}{
		{"block 1 quarantined", quarantine, nil, nil, "FAIL", "x04-a-planned-end"},
		{"block 1 quarantined, no claims.json", quarantine, nil, []string{"claims.json"}, "FAIL", "x04-a-planned-end"},
		{"block 1 quarantined, no slices.json", quarantine, nil, []string{"slices.json"}, "FAIL", "x04-a-planned-end"},
		{"block 1 quarantined, no steps.txt", quarantine, nil, []string{"steps.txt"}, "FAIL", "x04-a-planned-end"},
		// Nothing says which block is block 1.
		{"block 1 quarantined, no handover.json", quarantine, nil, []string{"handover.json"}, "INVALID", "x04-a-planned-end"},
		{"C prepared early", earlyPrepare, nil, nil, "FAIL", "x04-order"},
		{"C prepared early, no claims.json", earlyPrepare, nil, []string{"claims.json"}, "FAIL", "x04-order"},
		{"C prepared early, no slices.json", earlyPrepare, nil, []string{"slices.json"}, "FAIL", "x04-order"},
		{"a packet of call a in the quiet window", quarantine[:2], fromA, []string{"claims.json", "slices.json"}, "FAIL", "x04-a-c-isolation"},
		{"block 1 quarantined, no node log", quarantine, nil, []string{"node-worker-a-node-1.log"}, "FAIL", "x04-a-planned-end"},
		{"nothing wrong, no slices.json", nil, nil, []string{"slices.json"}, "INVALID", "x04-topology"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolationRun(t, tc.record, tc.udps)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): stepsLog(rows(0, 13)...)})
			if len(tc.record) == 3 && tc.kind == "x04-a-planned-end" {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): bq})
			}
			for _, f := range tc.missing {
				if err := os.Remove(filepath.Join(dir, f)); err != nil {
					t.Fatal(err)
				}
			}
			var r g1.VariantRun
			if err := r.JudgeFiles("X04", dir, dir, func(dir string) ([]g1.Observation, error) { return JudgeX04(dir, "main") }); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == tc.kind })
			result := map[string]runjson.JudgmentResult{"FAIL": "fail", "INVALID": "void"}[tc.want]
			if string(r.Verdict.Value) != tc.want || len(r.Observations) != 15 || i < 0 || r.Observations[i].Result != result {
				t.Errorf("verdict %+v of %+v, want %s for %s", r.Verdict, r.Observations, tc.want, tc.kind)
			}
		})
	}
	// The driver stopped before call c.
	noC := isolationRun(t, earlyPrepare, nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(noC, "handover.json"): `{"block": "b-1", "new": "c"}`})
	if obs, err := JudgeX04(noC, "main"); err != nil || !first(obs[1], "x04-order", "fail ") {
		t.Errorf("JudgeX04() of a C prepared early, without call c's Call-ID = %+v, %v; want x04-order to fail", obs, err)
	}
	// The driver stopped before relay C had a claim.
	for want, to := range map[string]string{"fail b-1 went from Cooling to Prepared": "Prepared", "void handover.json names no block or claim": "Available"} {
		dir := isolationRun(t, []events.Event{event(1, 90, "block-state", `{"block": "b-1", "from": "Cooling", "to": "`+to+`"}`)}, nil)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "handover.json"): `{"block": "b-1"}`})
		if obs, err := JudgeX04(dir, "main"); err != nil || !first(obs[1], "x04-order", want) {
			t.Errorf("JudgeX04() without C's claim, Cooling to %s = %+v, %v; want %q", to, obs, err, want)
		}
	}
	// Without two blocks, what the driver missed does not fail the run.
	for want, rec := range map[string][]events.Event{"FAIL": quarantine, "INVALID": nil} {
		dir := isolationRun(t, rec, nil)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "slices.json"): `{"items": []}`, filepath.Join(dir, "missed.txt"): "cluster: relay-c did not take block 1, b-1\n"})
		var r g1.VariantRun
		if err := r.JudgeFiles("X04", dir, dir, func(dir string) ([]g1.Observation, error) { return JudgeX04(dir, "main") }); err != nil {
			t.Fatal(err)
		}
		if string(r.Verdict.Value) != want || !strings.Contains(fmt.Sprint(r.Observations[0].Reasons), "the cluster has 0 blocks") {
			t.Errorf("without blocks: verdict %+v of %+v, want %s and why x04-topology does not hold", r.Verdict, r.Observations, want)
		}
	}
	// Nor does it without slices.json, which may have shown that.
	dir := isolationRun(t, nil, nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "missed.txt"): "cluster: relay-c did not take block 1, b-1\n"})
	if err := os.Remove(filepath.Join(dir, "slices.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeX04(dir, "main"); err != nil || obs[0].Result != "void" || obs[len(obs)-1].Kind != "x04-missed" || obs[len(obs)-1].Result != "void" {
		t.Errorf("JudgeX04() of a run without slices.json whose C took another block = %+v, %v; want x04-topology and x04-missed void", obs, err)
	}
	// The driver ended in order as C took another block.
	dir = isolationRun(t, nil, nil)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "missed.txt"): "cluster: relay-c did not take block 1, b-1\n"})
	if obs, err := JudgeX04(dir, "main"); err != nil || !first(obs[len(obs)-1], "x04-missed", "fail relay-c did not take block 1") {
		t.Errorf("JudgeX04() of a run whose C took another block = %+v, %v; want x04-missed to fail", obs, err)
	}
}
