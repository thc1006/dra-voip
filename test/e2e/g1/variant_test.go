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
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestJudge(t *testing.T) {
	holds := Observation{Kind: "k01-precondition", Result: "holds"}
	void := Observation{Kind: "k01-del-order", Result: "void", Reasons: []runjson.Reason{"observation-requirement/k01-del-order: v"}}
	fail := Observation{Kind: "k01-ready", Result: "fail", Reasons: []runjson.Reason{"acceptance-limit/k01-ready: f"}}
	setup := Observation{Kind: "k01-precondition", Result: "void", Reasons: []runjson.Reason{"precondition/k01-precondition: p"}}
	for _, tc := range []struct {
		name string
		obs  []Observation
		want runjson.Verdict
	}{
		{"all hold", []Observation{holds, holds}, runjson.Verdict{Value: "PASS"}},
		{"a fail over a void", []Observation{holds, void, fail}, runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: fail.Reasons}},
		{"a void", []Observation{holds, void}, runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: void.Reasons}},
		{"setup not K01's", []Observation{fail, setup}, runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: setup.Reasons}},
		{"a void first is no precondition", []Observation{void, fail}, runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: fail.Reasons}},
		{"second layer not reached", []Observation{holds, {Kind: "d10-second-layer", Result: "void", Reasons: []runjson.Reason{notReached}}}, runjson.Verdict{Value: "PASS"}},
	} {
		r := VariantRun{Observations: tc.obs}
		r.Judge()
		if got := *r.Verdict; got.Value != tc.want.Value || got.Cause != tc.want.Cause || !slices.Equal(got.Reasons, tc.want.Reasons) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Of these results only holds passes, and one that no judge should give voids
// the run with that result in the reason.
func TestJudgeResults(t *testing.T) {
	for result, want := range map[runjson.JudgmentResult]runjson.Verdict{
		"holds":             {Value: "PASS"},
		"fail":              {Value: "FAIL", Reasons: []runjson.Reason{"r"}},
		"void":              {Value: "INVALID", Reasons: []runjson.Reason{"r"}},
		"injection-invalid": {Value: "INVALID", Reasons: []runjson.Reason{`observation-requirement/k01-ready: unknown result "injection-invalid"`}},
		"":                  {Value: "INVALID", Reasons: []runjson.Reason{`observation-requirement/k01-ready: unknown result ""`}},
		"failed":            {Value: "INVALID", Reasons: []runjson.Reason{`observation-requirement/k01-ready: unknown result "failed"`}},
		"Fail":              {Value: "INVALID", Reasons: []runjson.Reason{`observation-requirement/k01-ready: unknown result "Fail"`}},
		"f\u00e4il":         {Value: "INVALID", Reasons: []runjson.Reason{`observation-requirement/k01-ready: unknown result "f\u00e4il"`}},
	} {
		o := Observation{Kind: "k01-ready", Result: result}
		if result != "holds" {
			o.Reasons = []runjson.Reason{"r"}
		}
		r := VariantRun{Observations: []Observation{o}}
		if r.Judge(); r.Verdict.Value != want.Value || !slices.Equal(r.Verdict.Reasons, want.Reasons) {
			t.Errorf("result %q: got %+v, want %+v", result, *r.Verdict, want)
		}
	}
	for result, want := range map[runjson.JudgmentResult]runjson.Verdict{
		"fail": {Value: "FAIL", Reasons: []runjson.Reason{"observation-requirement/k01-serves: fail without a reason"}},
		"void": {Value: "INVALID", Reasons: []runjson.Reason{"observation-requirement/k01-serves: void without a reason"}},
	} {
		r := VariantRun{Observations: []Observation{{Kind: "k01-serves", Result: result}}}
		if r.Judge(); r.Verdict.Value != want.Value || !slices.Equal(r.Verdict.Reasons, want.Reasons) {
			t.Errorf("result %q without a reason: got %+v, want %+v", result, *r.Verdict, want)
		}
	}
	for _, unknown := range []Observation{{Kind: "k01-ready"}, {Kind: "k01-precondition", Result: "failed"}} {
		r := VariantRun{Observations: []Observation{unknown, {Kind: "k01-serves", Result: "fail"}}}
		if r.Judge(); r.Verdict.Value != "FAIL" {
			t.Errorf("a fail beside %+v: got %+v, want FAIL", unknown, *r.Verdict)
		}
	}
}

// A run needs an observation that holds to pass.
func TestJudgeNoneHolds(t *testing.T) {
	second := Observation{Kind: "d10-second-layer", Result: "void", Reasons: []runjson.Reason{notReached}}
	logs := Observation{Kind: nodeLogs, Result: "holds"}
	cooling := Observation{Kind: coolingRead, Result: "holds"}
	served := Observation{Kind: metricsServed, Result: "holds"}
	for _, obs := range [][]Observation{nil, {second}, {logs}, {cooling}, {served}, {second, logs, cooling, served}} {
		r := VariantRun{Observations: obs}
		want := []runjson.Reason{"observation-requirement/verdict: no observation holds"}
		if r.Judge(); r.Verdict.Value != "INVALID" || !slices.Equal(r.Verdict.Reasons, want) {
			t.Errorf("%+v: got %+v, want INVALID %q", obs, *r.Verdict, want)
		}
	}
}

func TestSaveAndWrite(t *testing.T) {
	dir := t.TempDir()
	var r VariantRun
	if err := r.Save(dir, "events-worker", "component-log", "nodes/worker-events.jsonl", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	want := runjson.File{ID: "events-worker", Kind: "component-log", Path: "nodes/worker-events.jsonl",
		SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", Bytes: 3}
	if len(r.Files) != 1 || r.Files[0] != want {
		t.Errorf("files: got %+v, want %+v", r.Files, want)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "nodes", "worker-events.jsonl")); err != nil || string(b) != "abc" {
		t.Errorf("saved file: got %q, %v", b, err)
	}
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	if err := r.Write(dir); err == nil {
		t.Error("run.json was written twice")
	}
}

func TestNoteFaults(t *testing.T) {
	dir := t.TempDir()
	r := VariantRun{Run: runjson.Run{Injections: []runjson.Injection{{ID: "vm-reset", Kind: "vm-reset", Host: "worker-a"}}}}
	r.NoteFaults("worker", []byte("prepare/cdi-write error\nprepare/before-commit pause\nprepare/cdi-write error\n"))
	r.NoteFaults("worker", []byte("prepare/cdi-write error\n"))
	r.NoteFaults("worker2", nil)
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	var got runjson.Run
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err == nil {
		err = json.Unmarshal(b, &got)
	}
	var rules []string
	for _, in := range got.Injections {
		rules = append(rules, fmt.Sprintf("%s %s %s", in.Kind, in.Host, in.Rule))
	}
	want := []string{"vm-reset worker-a ", "fault-point worker prepare/cdi-write error", "fault-point worker prepare/before-commit pause"}
	if err != nil || !slices.Equal(rules, want) || got.Events.FaultInjections != 3 {
		t.Errorf("injections %q (%v), fault injections %d; want %q, 3", rules, err, got.Events.FaultInjections, want)
	}
}

func TestListRest(t *testing.T) {
	dir, r := t.TempDir(), VariantRun{}
	if err := r.Save(dir, "watch-pods", "api-snapshot", "watches/pods.json", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"watches/slices.json", "prepare", "run.json", "cluster/cluster.json", "image-e2e-faults/Containerfile"} {
		name := filepath.Join(dir, path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, []byte("abc"), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.ListRest(dir); err != nil {
		t.Fatal(err)
	}
	const sum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	want := []runjson.File{
		{ID: "watch-pods", Kind: "api-snapshot", Path: "watches/pods.json", SHA256: sum, Bytes: 3},
		{ID: "prepare", Kind: "harness-log", Path: "prepare", SHA256: sum, Bytes: 3},
		{ID: "watches-slices.json", Kind: "api-snapshot", Path: "watches/slices.json", SHA256: sum, Bytes: 3},
	}
	if !slices.Equal(r.Files, want) {
		t.Errorf("run.json lists %+v, want %+v", r.Files, want)
	}
}

func TestSaveWaitError(t *testing.T) {
	dir := t.TempDir()
	var r VariantRun
	if err := r.SaveWaitError(dir, "wait-spec", nil); err != nil || len(r.Files) != 0 {
		t.Errorf("nil error: %v, files %+v, want none", err, r.Files)
	}
	if err := r.SaveWaitError(dir, "wait-config-dir", errors.New("connection refused")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "wait-config-dir.txt"))
	if err != nil || string(b) != "connection refused\n" || len(r.Files) != 1 || r.Files[0].Kind != "harness-log" {
		t.Errorf("kept %q (%v), files %+v, want the error as harness log wait-config-dir", b, err, r.Files)
	}
}

func TestSaveAgain(t *testing.T) {
	dir := t.TempDir()
	var r VariantRun
	for _, b := range []string{"abc", "x"} {
		if err := r.Save(dir, "state-db-commit", "state-db", "state-commit.db", []byte(b)); err != nil {
			t.Fatal(err)
		}
	}
	want := runjson.File{ID: "state-db-commit", Kind: "state-db", Path: "state-commit.db",
		SHA256: "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881", Bytes: 1}
	if len(r.Files) != 1 || r.Files[0] != want {
		t.Errorf("files: got %+v, want %+v", r.Files, want)
	}
}

// Save and JudgeFiles replace a file instead of writing into it, so what
// opened the old one still reads all of it.
func TestFilesReplaced(t *testing.T) {
	dir := t.TempDir()
	for name, write := range map[string]func(r *VariantRun, text string) error{
		"node.log": func(r *VariantRun, text string) error {
			return r.Save(dir, "node", "component-log", "node.log", []byte(text))
		},
		"verdict.json": func(r *VariantRun, text string) error {
			return r.JudgeFiles("D12", dir, dir, func(string) ([]Observation, error) { return nil, errors.New(text) })
		},
	} {
		if err := write(&VariantRun{}, "first"); err != nil {
			t.Fatal(err)
		}
		old, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := write(&VariantRun{}, "second"); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(old)
		_ = old.Close()
		if err != nil || !strings.Contains(string(b), "first") {
			t.Errorf("the old %s reads %q, %v after the next was written; want first", name, b, err)
		}
	}
}

// A write of run.json, plan.json or the summary that stops halfway leaves
// no file. The size limit holds for the whole process, so for go test's
// own log too: the writes run in another one.
func TestFilesWhole(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFilesWholeChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "DRAVOIP_FILES_WHOLE_CHILD="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestFilesWholeChild(t *testing.T) {
	root := os.Getenv("DRAVOIP_FILES_WHOLE_CHILD")
	if root == "" {
		t.Skip("run by TestFilesWhole")
	}
	signal.Ignore(syscall.SIGXFSZ)
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 10, Max: old.Max}); err != nil {
		t.Fatal(err)
	}
	// With -cover the process writes files at its end.
	defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old) }()
	for name, write := range map[string]func(dir string) error{
		"run.json": func(dir string) error { return new(VariantRun).Write(dir) },
		"plan.json": func(dir string) error {
			_, _, err := WritePlan(dir, testAttempt, 7)
			return err
		},
		"series-1-attempt-2.json": func(dir string) error {
			_, err := WriteSummary(dir, testAttempt, nil)
			return err
		},
	} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := write(dir); !errors.Is(err, syscall.EFBIG) {
			t.Errorf("%s: %v, want the size limit's error", name, err)
		}
		if left, err := os.ReadDir(dir); len(left) != 0 || err != nil {
			t.Errorf("%s: %q, %v left after a write that stopped, want no file", name, left, err)
		}
	}
}

func TestNotePods(t *testing.T) {
	const node = "localhost:5000/dra-voip/dra-voip-node@sha256:aa"
	const relay = "localhost:5000/dra-voip/voip-relay@sha256:bb"
	const faults = "localhost:5000/dra-voip/dra-voip-node@sha256:dd"
	// On the lab, containerd names an image by the tag it was loaded under.
	const controller = "localhost/dra-voip/voip-controller@sha256:c5"
	const labFaults = "localhost/dra-voip/dra-voip-node@sha256:d5"
	snapshot := `{"kind":"List","items":[
	{"kind":"Event","metadata":{"name":"e"},"reason":"WitnessSourceNone","count":1},
	{"kind":"Pod","metadata":{"name":"n","labels":{"app.kubernetes.io/name":"dra-voip-node"}},
	 "spec":{"containers":[{"name":"node","args":["--witness-source=none"]}]},
	 "status":{"phase":"Running","containerStatuses":[{"name":"node","image":"sha256:01","imageID":"` + node + `"}]}},
	{"kind":"Pod","metadata":{"name":"f","labels":{"app.kubernetes.io/name":"dra-voip-node"}},
	 "spec":{"containers":[{"name":"node","args":["--witness-source=none"]}]},
	 "status":{"phase":"Running","containerStatuses":[{"name":"node","image":"sha256:04","imageID":"` + faults + `"}]}},
	{"kind":"Pod","metadata":{"name":"c","labels":{"app.kubernetes.io/name":"voip-controller"}},
	 "spec":{"containers":[{"name":"controller","args":["--witness-source","kamailio"]}]},
	 "status":{"phase":"Pending"}},
	{"kind":"Pod","metadata":{"name":"relay-1"},"spec":{"containers":[{"name":"relay"}]},
	 "status":{"phase":"Running","initContainerStatuses":[{"name":"install","image":"sha256:02","imageID":"` + relay + `"}],
	  "containerStatuses":[{"name":"relay","image":"sha256:03","imageID":"docker.io/library/other@sha256:cc"}]}},
	{"kind":"Pod","metadata":{"name":"lab"},"spec":{"containers":[{"name":"c"}]},
	 "status":{"phase":"Running","containerStatuses":[{"name":"c","image":"localhost/dra-voip/voip-controller:93b4","imageID":"` + controller + `"},
	  {"name":"t","image":"localhost/dra-voip/dra-voip-node:faults","imageID":"` + labFaults + `"}]}}]}`
	recs := []kind.ImageRecord{{Image: "localhost/dra-voip/dra-voip-node:93b4", ImageID: "01"}, {Image: "localhost/dra-voip/voip-controller:93b4", ImageID: "05"}}
	recs[0].Upstream.Version, recs[0].Upstream.Commit = "93b4", "93b4c0"
	var r VariantRun
	for range 2 {
		if err := r.NotePods([]byte(snapshot), []string{node, relay, controller}, []string{faults, labFaults}, recs); err != nil {
			t.Fatal(err)
		}
	}
	want := []runjson.Image{{Name: "dra-voip-node", Ref: node, ID: "sha256:01"}, {Name: "dra-voip-node", Ref: faults, ID: "sha256:04"},
		{Name: "voip-relay", Ref: relay, ID: "sha256:02"}, {Name: "voip-controller", Ref: controller, ID: "sha256:05"},
		{Name: "dra-voip-node", Ref: labFaults}}
	want[0].Upstream = runjson.Upstream{Version: "93b4", Commit: "93b4c0"}
	if !slices.EqualFunc(r.Build.Images, want, func(a, b runjson.Image) bool {
		return a.Name == b.Name && a.Ref == b.Ref && a.ID == b.ID && a.Upstream == b.Upstream
	}) {
		t.Errorf("images: got %+v, want %+v", r.Build.Images, want)
	}
	if got := r.DRAVoIP.WitnessSource; len(got) != 1 || !slices.Equal(got["dra-voip-node"], []string{"none"}) {
		t.Errorf("witness sources: got %v, want dra-voip-node none only", got)
	}
	if got := r.DRAVoIP.TestBuilds; !slices.Equal(got, []string{faults, labFaults}) {
		t.Errorf("test builds: got %q, want %q and %q", got, faults, labFaults)
	}
}

func TestReadCluster(t *testing.T) {
	dir := t.TempDir()
	var r VariantRun
	if err := r.ReadCluster(dir); err == nil {
		t.Error("ReadCluster of a directory without cluster.json succeeded")
	}
	cluster := `{"serviceNodePortRange":"30000-32767","nodeImage":{"imageID":"76c6"},` +
		`"nodes":[{"name":"cp","nodeInfo":{"kernelVersion":"6.12.118+deb13-cloud-amd64","containerRuntimeVersion":"containerd://2.3.8"}},` +
		`{"name":"worker-a","nodeInfo":{"kernelVersion":"6.12.88","containerRuntimeVersion":"containerd://2.3.8"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "cluster.json"), []byte(cluster+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.ReadCluster(dir); err != nil {
		t.Fatal(err)
	}
	if got := r.Build.Tools; got.ContainerRuntime != "containerd 2.3.8" || got.Go != runtime.Version() {
		t.Errorf("tools: got %+v, want containerd 2.3.8 and %s", got, runtime.Version())
	}
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	var got struct{ Cluster json.RawMessage }
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil || json.Unmarshal(b, &got) != nil || !strings.Contains(string(got.Cluster), `"imageID": "76c6"`) {
		t.Errorf("run.json's cluster: got %s (%v), want the node image of %s", got.Cluster, err, cluster)
	}
}

func TestReadClusterKernels(t *testing.T) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(runjson.Schema()))
	if err != nil {
		t.Fatal(err)
	}
	id := doc.(map[string]any)["$id"].(string)
	c := jsonschema.NewCompiler()
	if err := c.AddResource(id, doc); err != nil {
		t.Fatal(err)
	}
	def, err := c.Compile(id + "#/$defs/Kernel")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		env      runjson.Environment
		releases [2]string
		want     []runjson.Kernel
	}{
		{"lab", [2]string{"6.12.118+deb13-cloud-amd64", "6.12.88"},
			[]runjson.Kernel{{Host: "cp", Role: "vm", Release: "6.12.118+deb13-cloud-amd64"}, {Host: "worker-a", Role: "vm", Release: "6.12.88"}}},
		{"kind", [2]string{"6.12.107+deb13-amd64", "6.12.107+deb13-amd64"},
			[]runjson.Kernel{{Host: "ci-runner", Role: "ci-runner", Release: "6.12.107+deb13-amd64"}}},
	} {
		t.Run(string(tc.env), func(t *testing.T) {
			dir := t.TempDir()
			cluster := fmt.Sprintf(`{"nodes":[{"name":"cp","nodeInfo":{"kernelVersion":%q,"containerRuntimeVersion":"containerd://2.3.8"}},`+
				`{"name":"worker-a","nodeInfo":{"kernelVersion":%q,"containerRuntimeVersion":"containerd://2.3.8"}}]}`, tc.releases[0], tc.releases[1])
			if err := os.WriteFile(filepath.Join(dir, "cluster.json"), []byte(cluster), 0o644); err != nil {
				t.Fatal(err)
			}
			var r VariantRun
			r.Environment = tc.env
			if err := r.ReadCluster(dir); err != nil {
				t.Fatal(err)
			}
			if got := r.Build.Kernels; !slices.Equal(got, tc.want) {
				t.Errorf("kernels: got %+v, want %+v", got, tc.want)
			}
			model, _ := g0a.CPUModel()
			if tc.env == "lab" {
				model = ""
			}
			if r.CPUModel != model {
				t.Errorf("CPU model: got %q, want %q", r.CPUModel, model)
			}
			for _, k := range r.Build.Kernels {
				b, err := json.Marshal(k)
				var v any
				if err == nil {
					v, err = jsonschema.UnmarshalJSON(bytes.NewReader(b))
				}
				if err == nil {
					err = def.Validate(v)
				}
				if err != nil {
					t.Errorf("kernel %s is not a run-v3 Kernel: %v", b, err)
				}
			}
		})
	}
}

func TestReadClusterNodeInfo(t *testing.T) {
	for _, tc := range []struct{ name, nodeInfo, want string }{
		{"no kernel", `{"containerRuntimeVersion":"containerd://2.3.8"}`, "worker-a has no kernelVersion"},
		{"no runtime", `{"kernelVersion":"6.12.88"}`, "worker-a has no containerRuntimeVersion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cluster := `{"nodes":[{"name":"worker-a","nodeInfo":` + tc.nodeInfo + `}]}`
			if err := os.WriteFile(filepath.Join(dir, "cluster.json"), []byte(cluster), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := new(VariantRun).ReadCluster(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadCluster of %s = %v, want an error saying %q", cluster, err, tc.want)
			}
		})
	}
}

func TestNoteSelfChecks(t *testing.T) {
	check := events.Event{Process: "P1", Kind: "self-check", Data: json.RawMessage(`{"failed":null,"netnsMode":"ioctl","warnings":null}`)}
	var r VariantRun
	r.NoteSelfChecks("worker", []events.Event{{Process: "P1", Kind: "register"}, check})
	r.NoteSelfChecks("worker", []events.Event{check, {Process: "P2", Kind: "self-check", Data: json.RawMessage(`{}`)}})
	got := r.DRAVoIP.SelfChecks
	if len(got) != 2 || got[0].Node != "worker" || got[0].Process != "P1" || string(got[0].Result) != string(check.Data) || got[1].Process != "P2" {
		t.Errorf("self checks: got %+v, want P1's of worker, then P2's", got)
	}
}

func TestNoteContainerd(t *testing.T) {
	var r VariantRun
	if err := r.NoteContainerd("worker", &debug.BuildInfo{Deps: []*debug.Module{{Path: "go.etcd.io/bbolt", Version: "v1.4.3"}}}); err == nil {
		t.Error("NoteContainerd of a containerd without the CDI module succeeded")
	}
	info := &debug.BuildInfo{Deps: []*debug.Module{
		{Path: "tags.cncf.io/container-device-interface/specs-go", Version: "v1.0.0"},
		{Path: "tags.cncf.io/container-device-interface", Version: "v1.1.0"},
	}}
	if err := r.NoteContainerd("worker", info); err != nil || r.CDI.Containerd["worker"] != "v1.1.0" {
		t.Errorf("NoteContainerd: got %v (%v), want worker at v1.1.0", r.CDI.Containerd, err)
	}
}

func TestNoteSpecs(t *testing.T) {
	var r VariantRun
	for _, specs := range []string{"", `{"cdiVersion":"0.3.0","kind":"dra.voip/endpoint"}` + "\n" + `{"cdiVersion":"0.3.0"}{"cdiVersion":"0.5.0"}`} {
		if err := r.NoteSpecs([]byte(specs)); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"0.3.0", "0.5.0"}; !slices.Equal(r.CDI.SpecVersions, want) {
		t.Errorf("spec versions: got %q, want %q", r.CDI.SpecVersions, want)
	}
	if err := r.NoteSpecs([]byte("{")); err == nil {
		t.Error("NoteSpecs of a cut spec succeeded")
	}
}

func TestJudgeCooling(t *testing.T) {
	const whole = `dra_voip_node_cooling_read_to_cas_seconds_bucket{le="+Inf"} 0
dra_voip_node_cooling_read_to_cas_seconds_sum 0
dra_voip_node_cooling_read_to_cas_seconds_count 0
`
	for _, tc := range []struct {
		name    string
		scrapes map[string][]byte
		want    []runjson.JudgmentResult
		verdict runjson.VerdictValue
	}{
		{"both workers", map[string][]byte{"dra-voip-node-w": []byte(whole), "dra-voip-node-w2": []byte(whole)}, []runjson.JudgmentResult{"holds"}, "PASS"},
		{"one without the histogram", map[string][]byte{"dra-voip-node-w": []byte(whole), "dra-voip-node-w2": []byte("up 1\n")}, []runjson.JudgmentResult{"fail"}, "FAIL"},
		{"only voip-controller answered", map[string][]byte{"voip-controller-w": []byte("up 1\n")}, nil, "PASS"},
	} {
		r := VariantRun{Observations: []Observation{NewObservation("cooling-inbound", nil, nil)}}
		r.JudgeCooling(tc.scrapes)
		r.Judge()
		var got []runjson.JudgmentResult
		for _, o := range r.Observations[1:] {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) || r.Verdict.Value != tc.verdict {
			t.Errorf("%s: got %q and %s, want %q and %s", tc.name, got, r.Verdict.Value, tc.want, tc.verdict)
		}
	}
}

func TestNoteCooling(t *testing.T) {
	scrape := `# HELP dra_voip_node_blocks Blocks of the node's record by state.
dra_voip_node_blocks{state="Available"} 1
# TYPE dra_voip_node_cooling_read_to_cas_seconds histogram
dra_voip_node_cooling_read_to_cas_seconds_bucket{le="0.005"} 0
dra_voip_node_cooling_read_to_cas_seconds_bucket{le="0.01"} 1
dra_voip_node_cooling_read_to_cas_seconds_bucket{le="+Inf"} 2
dra_voip_node_cooling_read_to_cas_seconds_sum 0.0375
dra_voip_node_cooling_read_to_cas_seconds_count 2
`
	var r VariantRun
	if err := r.NoteCooling("worker", []byte(scrape)); err != nil {
		t.Fatal(err)
	}
	want := Histogram{Node: "worker", Count: 2, Sum: 0.0375, Buckets: map[string]uint64{"0.005": 0, "0.01": 1, "+Inf": 2}}
	if got := r.DRAVoIP.CoolingReadToCAS; len(got) != 1 || got[0].Node != want.Node || got[0].Count != want.Count ||
		got[0].Sum != want.Sum || !maps.Equal(got[0].Buckets, want.Buckets) {
		t.Errorf("NoteCooling: got %+v, want %+v", got, want)
	}
	if err := r.NoteCooling("worker2", []byte("dra_voip_node_blocks{state=\"Available\"} 1\n")); err == nil || len(r.DRAVoIP.CoolingReadToCAS) != 1 {
		t.Errorf("NoteCooling of a scrape without the histogram: %v, %d histograms, want an error and 1", err, len(r.DRAVoIP.CoolingReadToCAS))
	}
}
