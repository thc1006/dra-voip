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
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var oracleSum = flag.String("oracle", "", "the SHA-256 of the approved oracle that judges D11's call 1")

// d11Serving is D11, whose stage is of the G2 path.
var d11Serving = labSpec{caseID: "D11", variants: []string{"serving"}, images: slices.Concat(StageImages, []string{"voip-kamailio-executor.json"}),
	judge: judgeD11, inputs: servingInputs}

// TestD11G2 runs D11 on the lab, with a Serving relay that carries a call.
//
//	LAB_HOST=host go test ./test/e2e/g1 -tags e2e -count=1 -timeout 150m -run 'TestD11G2$' -args -env=lab -evidence=DIR -stage=STAGE -oracle=SHA256 -purpose=formal
func TestD11G2(t *testing.T) {
	if _, err := oracle.LoadByHash(*oracleSum); err != nil {
		t.Fatalf("-oracle: %v", err)
	}
	labCase(t, d11Serving)
}

// servingInputs copies the attempt's plan in dir and the approved oracle
// to host, for both calls. A formal call has the netem of a cell that G0
// judged; g0run gives a check none.
func servingInputs(t *testing.T, host, dir string, r *runjson.Run) []string {
	approved, err := filepath.Abs(filepath.Join("..", "..", "media", "oracle", "approved"))
	if err != nil {
		t.Fatal(err)
	}
	in, file := path.Join("dra-voip-d11", "inputs", string(r.RunID)), *oracleSum+".json"
	push := slices.Concat([]string{"-c", `d=$0 o=$1 f=$2; shift 2; tar -cf - -C "$d" plan.json -C "$o" "$f" | ssh "$@"`, dir, approved, file},
		sshArgs(host), []string{"--", "mkdir", "-p", in, "&&", "tar", "-x", "-C", in})
	if _, err := kind.Command(".", "sh", push...); err != nil {
		t.Fatal(err)
	}
	// d11.sh gives the seed to the blocks and sets it installs too.
	r.Seed.Controls = append(slices.Clone(r.Seed.Controls), "inventory")
	words := fmt.Sprintf("-case M01 -purpose %s -oracle %s", r.Purpose, path.Join(in, file))
	if r.Purpose == "formal" {
		words += fmt.Sprintf(" -plan %s -series %d -attempt %d -netem-delay-ms 150 -netem-jitter-ms 70", path.Join(in, "plan.json"), r.Series, r.Attempt)
	}
	// ssh's remote shell splits the words.
	return []string{fmt.Sprintf("DEMO_SEED=%d", r.Seed.Value), "G0RUN_VARIANT='" + words + "'"}
}

// remoteSSH runs its command with a shell in $LAB_REMOTE, as sshd does in
// the user's home.
const remoteSSH = `#!/bin/sh
while [ "$1" != -- ]; do shift; done
shift
cd "$LAB_REMOTE" && exec sh -c "$*"
`

// servingScript is d11.sh of the stage: it keeps its words and variables,
// and leaves what every run needs in OUT.
const servingScript = `#!/bin/sh
printf '%s\n' "$*" "$LAB_PURPOSE" "$DEMO_SEED" "$G0RUN_VARIANT" >got
mkdir -p "$3" && cp -r "$LAB_RAW/." "$3"
`

func TestD11G2Inputs(t *testing.T) {
	restore(t, stage)
	restore(t, oracleSum)
	*stage, *oracleSum = "stage", slices.Sorted(maps.Keys(oracle.Approved))[0]
	pass := func(_ *testing.T, r *VariantRun, _ string) []Observation {
		r.Observations = []Observation{NewObservation("lab-exit", nil, nil)}
		r.Judge()
		return r.Observations
	}
	for purpose, formal := range map[runjson.Purpose]string{"check": "", "formal": " -plan %[1]s/plan.json -series 2 -attempt 3 -netem-delay-ms 150 -netem-jitter-ms 70"} {
		dir, remote, bin := t.TempDir(), t.TempDir(), t.TempDir()
		if err := errors.Join(os.Mkdir(filepath.Join(remote, "stage"), 0o755), os.WriteFile(filepath.Join(bin, "ssh"), []byte(remoteSSH), 0o755),
			os.WriteFile(filepath.Join(remote, "stage", "d11.sh"), []byte(servingScript), 0o755)); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("LAB_REMOTE", remote)
		t.Setenv("LAB_RAW", collected(t))
		a, s, err := WritePlan(dir, Attempt{CaseID: "D11", Series: 2, Attempt: 3, Variants: []string{"serving"}}, 7)
		if err != nil {
			t.Fatal(err)
		}
		r0, err := D11Run(purpose, a, "serving", s)
		if err != nil {
			t.Fatal(err)
		}
		r := d11(t, "lab.invalid", filepath.Join(dir, "serving"), r0, labSpec{judge: pass, inputs: servingInputs})
		in, out := "dra-voip-d11/inputs/"+string(r.RunID), "dra-voip-d11/runs/"+string(r.RunID)
		words := fmt.Sprintf("-case M01 -purpose %[2]s -oracle %[1]s/%[3]s.json"+formal, in, purpose, *oracleSum)
		want := fmt.Sprintf("serving stage %s\n%s\n7\n%s\n", out, purpose, words)
		if got, err := os.ReadFile(filepath.Join(remote, "got")); string(got) != want {
			t.Errorf("%s: d11.sh got %q (%v), want %q", purpose, got, err, want)
		}
		for name, from := range map[string]string{"plan.json": filepath.Join(dir, "plan.json"),
			*oracleSum + ".json": filepath.Join("..", "..", "media", "oracle", "approved", *oracleSum+".json")} {
			b, err := os.ReadFile(filepath.Join(remote, in, name))
			want, werr := os.ReadFile(from)
			if err := errors.Join(err, werr); err != nil || !bytes.Equal(b, want) {
				t.Errorf("%s: %s on the lab host is not %s: %v", purpose, name, from, err)
			}
		}
		if c := r.Seed.Controls; !slices.Contains(c, "inventory") || !slices.Contains(c, "test-order") {
			t.Errorf("%s: the seed controls %q, want the test order and the inventory", purpose, c)
		}
	}
}

// judgeServing judges what only D11's serving has: relay-1's device, whose
// block is Serving at the reset, relay-1 after it, the two calls, and
// Kamailio's log. It adds the G2 record to raw's run. Call 2 only shows
// that the relay carries a call at the reset; its media is not judged.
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
	// A d11.sh that stops may take the snapshot before the block is
	// quarantined. A quarantine that the snapshot shows is judged.
	seen := slices.ContainsFunc(quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block })
	if steps := raw.read("timeline", "timeline", "steps.txt"); !seen && !bytes.Contains(steps, []byte(" dra-voip-node registered\n")) {
		quarantines, err = nil, errors.New("steps.txt does not show that dra-voip-node registered")
	}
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
		RelayNotRestarted(int(raw.count("before/relay-1-containers.txt")), int(raw.count("after/relay-1-containers.txt")), int(raw.count("record/relay-1-containers.txt"))),
		FirstCall(filepath.Join(raw.dir, "raw"), raw.r.G2, recErr),
		CallCarried(running, packets("before/packets-first.txt"), packets("before/packets.txt")),
		KamailioGuards("d11-kamailio-guards", raw.r.G2),
	}
	if raw.r.Purpose == "formal" {
		obs = append(obs, CallsNetem(filepath.Join(raw.dir, "raw")))
	}
	// FirstCall writes call 1's judgments to it when it judges the call.
	raw.read("call-1-run", "lab-record", "call-1/run.json")
	raw.read("call-2-run", "lab-record", "call-2/run.json")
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

// TestJudgeServing changes one record of a serving run at a time, in three
// cases steps.txt too, and wants, of the six observations only serving
// has, just those that read it to change. A check that fails makes the run
// FAIL.
func TestJudgeServing(t *testing.T) {
	noRecord := false // in the case that is judged
	restore(t, &judgeFormal)
	judgeFormal = func(_ string, _ oracle.Params, path []runjson.Judgment, _ []runjson.File, g *runjson.G2) (runjson.Run, error) {
		if (g.ExecutorImage.Ref == "") != noRecord || (g.GuardLines == nil) != (len(path) == 1) {
			t.Errorf("call 1 judged with G2 record %+v and %+v, want the run's record if it has one, and a void without its counts", g, path)
		}
		if len(path) > 0 {
			return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "INVALID"}}, nil
		}
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	restore(t, &analyzeCall)
	analyzeCall = func(string, oracle.Params) (baseline.RunResult, error) { return baseline.RunResult{}, nil }
	restore(t, &netemChecks)
	netemChecks = func(dir string, uas []string, _ ...uint16) []runjson.Reason {
		if !slices.Equal(uas, []string{"ua-a", "ua-b"}) {
			t.Errorf("the netem of %s is checked for %q, want ua-a and ua-b", dir, uas)
		}
		if _, err := os.Stat(filepath.Join(dir, "no-netem")); err == nil {
			return []runjson.Reason{"execution/netem: none"}
		}
		return nil
	}
	checkCall := func(r *runjson.Run) {
		r.Purpose, r.CaseID, r.Variant, r.Outcome = "check", "M01", "", &runjson.Outcome{Declared: "pass", Holds: true}
		r.Judgments[1].Result, r.Judgments[1].Reasons = "holds", nil
	}
	const (
		quarantined = `{"kind":"BlockQuarantine","spec":{"block":"b0","reason":"BootChange"}}`
		// Only the kind tells it from a BlockQuarantine.
		pod = `{"kind":"Pod","spec":{"block":"b0","reason":"BootChange"}}`

		kamailioLog = "record/g2/logs/kamailio.log"
		ready       = " 1(8) NOTICE: <script>: G2-READY\n"
		reply403    = " 9(16) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n"
		shared      = " 9(16) WARNING: <script>: G2-SHARED-ADDRESS ea=10.77.0.12 ci=c1\n"
	)
	images, err := json.Marshal(map[string]any{"images": labImages})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, data string
		kinds            string // that read file
		want             runjson.JudgmentResult
	}{
		{name: "as designed"},
		{name: "check run"},
		{"another reason", "after/snapshot.json", `{"kind":"List","items":[` + strings.Replace(quarantined, "BootChange", "UnplannedEnd", 1) + `]}`, "d11-boot-change", "fail"},
		{"no quarantine", "after/snapshot.json", `{"kind":"List","items":[` + pod + `]}`, "d11-boot-change", "fail"},
		{"no snapshot", "after/snapshot.json", "", "d11-boot-change", "void"},
		{"stopped early, no quarantine", "after/snapshot.json", `{"kind":"List","items":[` + pod + `]}`, "d11-boot-change", "void"},
		{"no steps.txt, no quarantine", "after/snapshot.json", `{"kind":"List","items":[` + pod + `]}`, "d11-boot-change", "void"},
		{"stopped early, another reason", "after/snapshot.json", `{"kind":"List","items":[` + strings.Replace(quarantined, "BootChange", "UnplannedEnd", 1) + `]}`, "d11-boot-change", "fail"},
		{"not a list", "after/snapshot.json", `{"kind":"Status","status":"Failure"}`, "d11-boot-change", "void"},
		{"relay-1 ran again", "after/relay-1-containers.txt", "1\n", "d11-relay-not-restarted", "fail"},
		{"relay-1 ran again later", "record/relay-1-containers.txt", "1\n", "d11-relay-not-restarted", "fail"},
		{"containers not counted at the end", "record/relay-1-containers.txt", "", "d11-relay-not-restarted", "void"},
		{"relay-1 not found before the reset", "before/relay-1-containers.txt", "0\n", "d11-relay-not-restarted", "void"},
		{"containers not counted", "after/relay-1-containers.txt", "", "d11-relay-not-restarted", "void"},
		{"relay-1 not allocated", "before/claims.json", `{"kind":"List","items":[]}`, "d11-boot-change", "void"},
		{"no G2 record", "lab-images.json", "", "d11-call-1 d11-kamailio-guards", "void"},
		{"check run, no G2 record", "lab-images.json", "", "d11-call-1 d11-kamailio-guards", "void"},
		{"no Pods with the G2 record", "record/pods.json", "", "d11-call-1 d11-kamailio-guards", "void"},
		{"call 2 ended", "before/call-2.txt", "ended\n", "d11-call-carried", "void"},
		{"no media of call 2", "before/packets.txt", "100 2\n", "d11-call-carried", "void"},
		{"only the time of the packets", "before/packets.txt", "1798319309468025432\n", "d11-call-carried", "void"},
		{"first packets not read", "before/packets-first.txt", "", "d11-call-carried", "void"},
		{"call 1 without netem", "call-1/no-netem", "", "d11-netem", "void"},
		{"call 2 without netem", "call-2/no-netem", "", "d11-netem", "void"},
		{"check run without netem", "call-2/no-netem", "", "", ""},
		{"a 403", kamailioLog, ready + reply403, "d11-kamailio-guards", "fail"},
		{"a guard line", kamailioLog, ready + shared, "d11-kamailio-guards", "fail"},
		{"a 403 in a log without its start", kamailioLog, reply403, "d11-kamailio-guards", "fail"},
		{"an empty Kamailio log", kamailioLog, "", "d11-call-1 d11-kamailio-guards", "void"},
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
			"steps.txt": "2026-12-27T04:10:31.201Z dra-voip-node registered\n", "before/call-2.txt": "running\n", "before/packets-first.txt": "100 1\n", "before/packets.txt": "150 2\n", "call-2/run.json": "{}"}
		if tc.file != "" {
			files[tc.file] = tc.data
		}
		if strings.HasPrefix(tc.name, "stopped early") {
			files["steps.txt"] = "2026-12-27T04:10:31.201Z new boot new\n"
		} else if strings.HasPrefix(tc.name, "no steps.txt") {
			delete(files, "steps.txt")
		}
		for name, data := range files {
			p := filepath.Join(raw, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		noRecord = tc.name == "no G2 record" || tc.name == "no Pods with the G2 record"
		r := VariantRun{Run: runjson.Run{Variant: "serving", Purpose: "formal"}}
		kinds := []string{"d11-boot-change", "d11-relay-not-restarted", "d11-call-1", "d11-call-carried", "d11-kamailio-guards"}
		if strings.HasPrefix(tc.name, "check run") {
			r.Purpose = "check"
		} else {
			kinds = append(kinds, "d11-netem")
		}
		judgeD11(t, &r, dir)
		obs := r.Observations
		for _, kind := range kinds {
			want := runjson.JudgmentResult("holds")
			if slices.Contains(strings.Fields(tc.kinds), kind) {
				want = tc.want
			}
			i := slices.IndexFunc(obs, func(o Observation) bool { return o.Kind == kind })
			if i < 0 || obs[i].Result != want {
				t.Errorf("%s: %s is not %s in %+v", tc.name, kind, want, obs)
			}
		}
		if tc.want == "fail" && r.Verdict.Value != "FAIL" {
			t.Errorf("%s: verdict %+v, want FAIL", tc.name, r.Verdict)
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
		if r.Purpose == "check" && slices.ContainsFunc(obs, func(o Observation) bool { return o.Kind == "d11-netem" }) {
			t.Errorf("%s: d11-netem in %+v", tc.name, obs)
		}
		for _, call := range []runjson.RelPath{"raw/call-1/run.json", "raw/call-2/run.json"} {
			if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.Path == call }) {
				t.Errorf("%s: %s is not in the run's files", tc.name, call)
			}
		}
	}
}
