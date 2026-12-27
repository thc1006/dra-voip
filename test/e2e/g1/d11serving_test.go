//go:build e2e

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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeServing judges what only D11's serving has: relay-1's device, whose
// block is Serving at the reset, relay-1 after it, and the two calls. It
// adds the G2 record to raw's run. Call 2 only shows that the relay
// carries a call at the reset; its media is not judged.
func judgeServing(raw labRaw, device string) []Observation {
	_, block, _ := strings.Cut(device, "/")
	var built struct{ Images []lab.ImageRef }
	recErr := json.Unmarshal(raw.read("lab-images", "lab-record", "lab-images.json"), &built)
	if recErr == nil {
		recErr = raw.r.NoteG2(filepath.Join(raw.dir, "raw"), raw.read("g2-pods", "api-snapshot", "record/pods.json"), built.Images)
	}
	if err := raw.r.SaveWaitError(raw.dir, "g2-record-error", recErr); err != nil {
		raw.t.Fatal(err)
	}
	quarantines, err := blockQuarantines(raw.read("snapshot-after", "api-snapshot", "after/snapshot.json"))
	if err != nil {
		raw.t.Logf("after/snapshot.json: %v", err)
	}
	// d11.sh writes the count, then the time it was read.
	packets := func(name string) int64 {
		if raw.field("harness-log", name, 1) == "" {
			return -1
		}
		return raw.count(name)
	}
	running := raw.field("harness-log", "before/call-2.txt", 0) == "running"
	obs := []Observation{
		BootQuarantined(block, quarantines),
		RelayNotRestarted(int(raw.count("after/relay-1-containers.txt")), int(raw.count("record/relay-1-containers.txt"))),
		FirstCall(filepath.Join(raw.dir, "raw"), raw.r.G2, recErr),
		CallCarried(running, packets("before/packets-first.txt"), packets("before/packets.txt")),
	}
	// FirstCall writes call 1's judgments to it when it judges the call.
	raw.read("call-1-run", "lab-record", "call-1/run.json")
	return obs
}

// blockQuarantines returns the BlockQuarantines in snapshot, a List of
// several kinds, not nil when it was read.
func blockQuarantines(snapshot []byte) ([]v1alpha1.BlockQuarantine, error) {
	var list struct {
		Kind  string
		Items []json.RawMessage
	}
	if err := json.Unmarshal(snapshot, &list); err != nil {
		return nil, err
	}
	if list.Kind != "List" {
		return nil, fmt.Errorf("its kind is %q, not List", list.Kind)
	}
	out := []v1alpha1.BlockQuarantine{}
	for _, item := range list.Items {
		var kind struct{ Kind string }
		if err := json.Unmarshal(item, &kind); err != nil {
			return nil, err
		}
		if kind.Kind != "BlockQuarantine" {
			continue
		}
		var q v1alpha1.BlockQuarantine
		if err := json.Unmarshal(item, &q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// TestJudgeServing changes one record of a serving run at a time and
// wants, of the four observations only serving has, just the one that
// reads it to change.
func TestJudgeServing(t *testing.T) {
	restore(t, &judgeFormal)
	judgeFormal = func(_ string, _ oracle.Params, _ []runjson.Judgment, _ []runjson.File, g *runjson.G2) (runjson.Run, error) {
		if g.ExecutorImage.Ref == "" || g.GuardLines == nil {
			t.Errorf("call 1 judged with G2 record %+v, want the run's", g)
		}
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	restore(t, &analyzeCall)
	analyzeCall = func(string, oracle.Params) (baseline.RunResult, error) { return baseline.RunResult{}, nil }
	checkCall := func(r *runjson.Run) {
		r.Purpose, r.CaseID, r.Variant, r.Outcome = "check", "M01", "", &runjson.Outcome{Declared: "pass", Holds: true}
		r.Judgments[1].Result, r.Judgments[1].Reasons = "holds", nil
	}
	const (
		quarantined = `{"kind":"BlockQuarantine","spec":{"block":"b0","reason":"BootChange"}}`
		// Only the kind tells it from a BlockQuarantine.
		pod = `{"kind":"Pod","spec":{"block":"b0","reason":"BootChange"}}`
	)
	images, err := json.Marshal(map[string]any{"images": labImages})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, data string
		kind             string
		want             runjson.JudgmentResult
	}{
		{name: "as designed"},
		{name: "check run"},
		{"another reason", "after/snapshot.json", `{"kind":"List","items":[` + strings.Replace(quarantined, "BootChange", "UnplannedEnd", 1) + `]}`, "d11-boot-change", "fail"},
		{"no quarantine", "after/snapshot.json", `{"kind":"List","items":[` + pod + `]}`, "d11-boot-change", "fail"},
		{"no snapshot", "after/snapshot.json", "", "d11-boot-change", "void"},
		{"not a list", "after/snapshot.json", `{"kind":"Status","status":"Failure"}`, "d11-boot-change", "void"},
		{"relay-1 ran again", "after/relay-1-containers.txt", "1\n", "d11-relay-not-restarted", "fail"},
		{"relay-1 ran again later", "record/relay-1-containers.txt", "1\n", "d11-relay-not-restarted", "fail"},
		{"containers not counted at the end", "record/relay-1-containers.txt", "", "d11-relay-not-restarted", "void"},
		{"containers not counted", "after/relay-1-containers.txt", "", "d11-relay-not-restarted", "void"},
		{"relay-1 not allocated", "before/claims.json", `{"kind":"List","items":[]}`, "d11-boot-change", "void"},
		{"no G2 record", "lab-images.json", "", "d11-call-1", "void"},
		{"check run, no G2 record", "lab-images.json", "", "d11-call-1", "void"},
		{"no Pods with the G2 record", "record/pods.json", "", "d11-call-1", "void"},
		{"call 2 ended", "before/call-2.txt", "ended\n", "d11-call-carried", "void"},
		{"no media of call 2", "before/packets.txt", "100 2\n", "d11-call-carried", "void"},
		{"only the time of the packets", "before/packets.txt", "1798319309468025432\n", "d11-call-carried", "void"},
		{"first packets not read", "before/packets-first.txt", "", "d11-call-carried", "void"},
	} {
		dir := t.TempDir()
		raw := filepath.Join(dir, "raw")
		rec, pods := g2Record(t, nil)
		call := callRun(t, "lab-formal.json", func(*runjson.Run) {})
		if strings.HasPrefix(tc.name, "check run") {
			call = callRun(t, "g0b-baseline.json", checkCall)
		}
		if err := errors.Join(os.CopyFS(raw, os.DirFS(rec)), os.CopyFS(raw, os.DirFS(call))); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{"relay-1.txt": "claim c1\n", "lab-images.json": string(images), "record/pods.json": string(pods),
			"before/claims.json":  `{"kind":"List","items":[{"metadata":{"uid":"c1"},"status":{"allocation":{"devices":{"results":[{"pool":"p","device":"b0"}]}}}}]}`,
			"after/snapshot.json": `{"kind":"List","items":[` + pod + "," + quarantined + `]}`, "before/relay-1-containers.txt": "2\n", "after/relay-1-containers.txt": "0\n", "record/relay-1-containers.txt": "0\n",
			"before/call-2.txt": "running\n", "before/packets-first.txt": "100 1\n", "before/packets.txt": "150 2\n"}
		if tc.file != "" {
			files[tc.file] = tc.data
		}
		for name, data := range files {
			p := filepath.Join(raw, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: "serving", Purpose: "formal"}}
		judgeD11(t, &r, dir)
		obs := r.Observations
		for _, kind := range []string{"d11-boot-change", "d11-relay-not-restarted", "d11-call-1", "d11-call-carried"} {
			want := runjson.JudgmentResult("holds")
			if kind == tc.kind {
				want = tc.want
			}
			i := slices.IndexFunc(obs, func(o Observation) bool { return o.Kind == kind })
			if i < 0 || obs[i].Result != want {
				t.Errorf("%s: %s is not %s in %+v", tc.name, kind, want, obs)
			}
		}
		// relay-1 has its containers before the reset, and kubelet does not
		// prepare its claim again.
		for _, o := range obs {
			if o.Kind == "d11-same-cdi" && slices.ContainsFunc(o.Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), "containers before the reset") }) {
				t.Errorf("%s: d11-same-cdi judged as in prepared: %q", tc.name, o.Reasons)
			}
		}
		if !slices.ContainsFunc(obs, func(o Observation) bool { return o.Kind == "d11-quarantined-new-uid-rejected" }) {
			t.Errorf("%s: no d11-quarantined-new-uid-rejected in %+v", tc.name, obs)
		}
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.Path == "raw/call-1/run.json" }) {
			t.Errorf("%s: call 1's run.json is not in the run's files", tc.name)
		}
	}
}
