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

package main

import (
	"bytes"
	"encoding/json"
	"errors"

	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
)

// writeFiles writes executable files by name.
func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for name, b := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLabDryRun(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "T01"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	labctl, dir := filepath.Join(state, "bin", "current", "labctl"), filepath.Join(ev, "T01", "relay-ready")
	want := []string{
		labctl + " revert -state " + state,
		"lock .dra-voip-lab.lock",
		"hack/lab/g3.sh install /stage " + dir,
		"test/e2e/g3/t01.sh " + dir,
		"hack/lab/g3.sh record /stage " + dir,
		labctl + " revert -state " + state,
		labctl + " check -state " + state,
	}
	if got := strings.Split(strings.TrimSpace(out.String()), "\n"); !slices.Equal(got, want) {
		t.Errorf("dry run printed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if entries, _ := os.ReadDir(ev); len(entries) != 0 {
		t.Errorf("a dry run left %d entries in the evidence directory, want none", len(entries))
	}
}

// A run on the lab reverts the lab, installs, runs its driver with the
// lab lock held, records what hack/lab/g3.sh leaves, and reverts and
// checks the lab at the end.
func TestLabRun(t *testing.T) {
	root, state, dir, home := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	calls := filepath.Join(state, "calls")
	record := `set -e; r=$3/record; mkdir -p "$r"
printf '{"nodes": [{"name": "worker-a", "nodeInfo": {"kernelVersion": "6.12", "containerRuntimeVersion": "containerd://2.1"}}]}' >"$r/cluster.json"
printf '{"items": [{"kind": "Pod", "metadata": {"name": "vc", "labels": {"app.kubernetes.io/name": "voip-controller"}},
  "spec": {"containers": [{"name": "c", "args": ["--relay-start-deadline=0s"]}]}}]}' >"$r/pods.json"
for w in worker-a worker-b; do
  printf 'dep\ttags.cncf.io/container-device-interface\tv1.1.0\n' >"$r/containerd-$w.txt"
  printf 'dravoip-event {"process": "P-%s", "kind": "self-check", "data": {}}\n' "$w" >"$r/dra-voip-node-$w.log"
done`
	writeFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1 $4\" >>" + calls + "\n[ \"$1\" = install ] && exit 0\n" + record + "\n",
		filepath.Join(root, "driver.sh"): "#!/bin/sh\nflock -n \"$HOME/.dra-voip-lab.lock\" true || echo locked >\"$1/locked\"\n" +
			"[ \"$(readlink /proc/self/fd/3)\" = \"$HOME/.dra-voip-lab.lock\" ] && echo fd3 >\"$1/fd3\"\n" +
			"echo \"driver $KUBECONFIG\" >>" + calls + "\n",
	})
	l := &labRun{root: root, state: state, stage: "/stage", install: []string{"hold-relay"}}
	kc, err := l.kubeconfig()
	if err != nil {
		t.Fatal(err)
	}
	g3.Judges["T99"] = func(string) ([]g1.Observation, error) { return nil, nil }
	t.Cleanup(func() { delete(g3.Judges, "T99") })
	rn := &g3.Runner{Root: root, Head: "c0ffee", Env: []string{"KUBECONFIG=" + kc}, Setup: l.setup, Look: l.look, Files: l.files}
	c := g3.Case{ID: "T99", Driver: "driver.sh", Variants: []g3.Variant{{Name: "one"}}}
	a := g1.Attempt{CaseID: "T99", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if err := l.end(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(calls)
	if want := "revert\ng3 install hold-relay\ndriver " + filepath.Join(state, "builds", "b1", "kubeconfig") + "\ng3 record \nrevert\ncheck\n"; string(b) != want {
		t.Errorf("steps\n%s\nwant\n%s", b, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "one", "locked")); err != nil {
		t.Errorf("the driver ran without the lab lock held: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "one", "fd3")); err != nil {
		t.Errorf("the driver did not get the lab lock as fd 3: %v", err)
	}
	r := readRun(t, filepath.Join(dir, "one", "run.json"))
	if r.CDI.Containerd["worker-b"] != "v1.1.0" || len(r.DRAVoIP.SelfChecks) != 2 || r.Verdict.Value != "PASS" ||
		!slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == "g3-start-deadline" && o.Result == "holds" }) {
		t.Errorf("run.json: %s %q, CDI %v, self-checks %+v, observations %+v; want PASS with both workers and g3-start-deadline",
			r.Verdict.Value, r.Verdict.Reasons, r.CDI.Containerd, r.DRAVoIP.SelfChecks, r.Observations)
	}
	if l.lock != nil {
		t.Error("the lab lock is still held after the run")
	}
}

func TestLabScriptUsage(t *testing.T) {
	script := filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh")
	for _, args := range [][]string{nil, {"install", "/s", "/o", "faults"}, {"record", "/s", "/o", "x"}, {"remove", "/s", "/o"}} {
		err := exec.Command(script, args...).Run()
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 2 {
			t.Errorf("g3.sh %q: %v, want exit status 2", args, err)
		}
	}
}

func readRun(t *testing.T, file string) g1.VariantRun {
	t.Helper()
	var r g1.VariantRun
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		t.Fatal(err)
	}
	return r
}
