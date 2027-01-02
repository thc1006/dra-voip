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
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
	"github.com/thc1006/dra-voip/internal/proc/proctest"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestLabDryRun(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "T01"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	labctl, dir := filepath.Join(state, "bin", "current", "labctl"), filepath.Join(ev, "T01", "relay-ready")
	want := []string{
		labctl + " revert -state " + state,
		"lock .dra-voip-lab.lock",
		"mark needs-revert",
		"hack/lab/g3.sh install /stage " + dir + " g2 blocks=2 seed=7",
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

// A dry run prints the variants in the order that the plan of an attempt
// with its seed has.
func TestLabDryRunOrder(t *testing.T) {
	variants := []string{"dra", "kubevoip-widen", "kubevoip-replicas"}
	for _, seed := range []uint64{1, 2, 3} {
		plan, _, err := g1.WritePlan(t.TempDir(), g1.Attempt{CaseID: "B02", Variants: variants}, seed)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=/ev", "-stage=/stage", "-lab-state=/state", "-dry-run", fmt.Sprintf("-seed=%d", seed), "B02"}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		var got []string
		for line := range strings.Lines(out.String()) {
			if strings.Contains(line, "test/e2e/g3/b02") {
				got = append(got, filepath.Base(strings.TrimSpace(line)))
			}
		}
		if !slices.Equal(got, plan.Variants) {
			t.Errorf("seed %d: dry run printed %q, want %q", seed, got, plan.Variants)
		}
	}
}

// A run on the lab reverts the lab, marks it to revert, installs, runs
// its driver with the lab lock held, records what hack/lab/g3.sh leaves,
// and reverts and checks the lab at the end.
func TestLabRun(t *testing.T) {
	root, state, dir, home, stage := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	// g3.sh works on the runner's lab, not on one this process names.
	t.Setenv("LAB_STATE", "/elsewhere")
	calls, mark := filepath.Join(state, "calls"), filepath.Join(state, "builds", buildID, "needs-revert")
	if err := os.MkdirAll(filepath.Dir(mark), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, labBuild(t, state, stage))
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n[ \"$1\" != revert ] || rm -f " + mark + "\n" +
			"echo \"$1 said\"\necho \"$1 warned\" >&2\n",
		filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\necho \"g3 $1 $4\" >>" + calls + "\necho \"$LAB_STATE\" >>\"$3/lab-state\"\n" +
			"[ \"$1\" = install ] && { cp " + mark + " \"$3/mark.json\"; exit 0; }\n" + record(controllerPod) + "\n",
		filepath.Join(root, "driver.sh"): "#!/bin/sh\nflock -n \"$HOME/.dra-voip-lab.lock\" true || echo locked >\"$1/locked\"\n" +
			"[ \"$(readlink /proc/self/fd/3)\" = \"$HOME/.dra-voip-lab.lock\" ] && echo fd3 >\"$1/fd3\"\n" +
			"echo \"driver $KUBECONFIG\" >>" + calls + "\n",
	})
	l := &labRun{root: root, state: state, stage: stage, install: []string{"hold-relay"}}
	kc, err := l.kubeconfig()
	if err != nil {
		t.Fatal(err)
	}
	g3.Judges["T99"] = func(string) ([]g1.Observation, error) { return []g1.Observation{{Kind: "t99", Result: "holds"}}, nil }
	t.Cleanup(func() { delete(g3.Judges, "T99") })
	rn := &g3.Runner{Root: root, Head: "c0ffee", Env: []string{"KUBECONFIG=" + kc}, Setup: l.setup, Look: l.look, Files: l.files}
	c := g3.Case{ID: "T99", Driver: "driver.sh", Variants: []g3.Variant{{Name: "one"}}}
	a := g1.Attempt{CaseID: "T99", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if err := l.end(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(calls)
	if want := "revert\ng3 install hold-relay\ndriver " + filepath.Join(state, "builds", buildID, "kubeconfig") + "\ng3 record \nrevert\ncheck\n"; string(b) != want {
		t.Errorf("steps\n%s\nwant\n%s", b, want)
	}
	for name, want := range map[string]string{"one/revert.txt": "revert", "end-revert.txt": "revert", "end-check.txt": "check"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want+" said\n"+want+" warned\n" {
			t.Errorf("%s = %q (%v), want labctl %s's output", name, b, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "one", "locked")); err != nil {
		t.Errorf("the driver ran without the lab lock held: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "one", "fd3")); err != nil {
		t.Errorf("the driver did not get the lab lock as fd 3: %v", err)
	}
	var n labctl.NeedsRevert
	if b, err := os.ReadFile(filepath.Join(dir, "one", "mark.json")); err != nil {
		t.Errorf("the lab was not marked to revert before the install: %v", err)
	} else if err := json.Unmarshal(b, &n); err != nil || n.RunID != "g3-one" || !strings.Contains(n.Reason, filepath.Join(dir, "one")) {
		t.Errorf("needs-revert at the install: %s (%v), want run g3-one and the run's directory", b, err)
	}
	r := readRun(t, filepath.Join(dir, "one", "run.json"))
	if r.CDI.Containerd["worker-b"] != "v1.1.0" || len(r.DRAVoIP.SelfChecks) != 2 || r.Verdict.Value != "PASS" ||
		!slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == "g3-start-deadline" && o.Result == "holds" }) {
		t.Errorf("run.json: %s %q, CDI %v, self-checks %+v, observations %+v; want PASS with both workers and g3-start-deadline",
			r.Verdict.Value, r.Verdict.Reasons, r.CDI.Containerd, r.DRAVoIP.SelfChecks, r.Observations)
	}
	if len(r.Build.Images) != 2 || r.Build.Images[0].ID != "sha256:22" || r.Build.Images[0].Upstream.Commit != "c0ffee" ||
		r.Build.Images[1].ID != "sha256:81fa29926d95fc815788cb90aafd30e9fd3a5b5efc474ca834daa133dfe504b3" || len(r.DRAVoIP.TestBuilds) != 0 {
		t.Errorf("run.json: images %+v, test builds %q; want voip-controller with the stage's record, rtpengine with the build's, no test build",
			r.Build.Images, r.DRAVoIP.TestBuilds)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "one", "lab-state")); err != nil || string(b) != state+"\n"+state+"\n" {
		t.Errorf("g3.sh install and record ran with LAB_STATE %q (%v), want %s for both", b, err, state)
	}
	if l.lock != nil {
		t.Error("the lab lock is still held after the run")
	}
}

// A run canceled after its install, as on SIGTERM, is still recorded,
// and the lab is still reverted and checked; the mark of the install
// stays until that revert.
func TestLabCanceled(t *testing.T) {
	root, state, dir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	calls, mark := filepath.Join(state, "calls"), filepath.Join(state, "builds", "b1", "needs-revert")
	if err := os.MkdirAll(filepath.Dir(mark), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n",
	}
	labfake.WriteFiles(t, files)
	l := &labRun{root: root, state: state, stage: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	if err := l.setup(ctx, &g1.VariantRun{}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("no needs-revert mark after the install: %v", err)
	}
	cancel()
	_ = l.look(ctx, &g1.VariantRun{}, dir)
	if err := l.end(ctx, dir); err != nil {
		t.Errorf("end after the cancel: %v", err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "revert\ng3 install\ng3 record\nrevert\ncheck\n" {
		t.Errorf("steps\n%s\nwant the record, the revert and the check after the cancel", b)
	}
}

// buildID is the lab build of testdata/build-images.json, that build's
// images.json as labctl up wrote it, with three of its five images cut.
const buildID = "lab-20261211T223656Z-d7d2"

// labBuild is a lab state whose build loaded RTPengine itself and pulled
// Kamailio, and a stage with the image record of voip-controller.
func labBuild(t *testing.T, state, stage string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "build-images.json"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		filepath.Join(state, "current"):                        buildID + "\n",
		filepath.Join(state, "builds", buildID, "images.json"): string(b),
		// The stage keeps the image records next to images/, as docs/lab.md makes it.
		filepath.Join(stage, "voip-controller.json"): `{"image": "localhost/dra-voip/voip-controller:c0ffee", "imageID": "22",
  "upstream": {"version": "c0ffee", "commit": "c0ffee"}}`,
		filepath.Join(stage, "images", "voip-controller.oci.tar"): "",
	}
}

// controllerPod is a Pod list of voip-controller with a start deadline of 0.
const controllerPod = `{"items": [{"kind": "Pod", "metadata": {"name": "vc", "labels": {"app.kubernetes.io/name": "voip-controller"}},
  "spec": {"containers": [{"name": "c", "args": ["--relay-start-deadline=0s"]}]},
  "status": {"containerStatuses": [{"name": "c", "image": "localhost/dra-voip/voip-controller:c0ffee",
    "imageID": "localhost/dra-voip/voip-controller@sha256:11"},
   {"name": "rtpengine", "image": "localhost/dra-voip/rtpengine:mr26.0.1.30", "imageID": "localhost/dra-voip/rtpengine@sha256:4f"}]}}]}`

// record is the part of a fake hack/lab/g3.sh that records the lab host, a
// cluster of one worker running the Pods of pods, and both workers' containerd and
// dra-voip-node.
func record(pods string) string {
	return `set -e; r=$3/record; mkdir -p "$r"
printf '{"nodes": [{"name": "worker-a", "nodeInfo": {"kernelVersion": "6.12", "containerRuntimeVersion": "containerd://2.1"}}]}' >"$r/cluster.json"
echo 6.12.88 >"$r/kernel-release.txt"
echo 11.3.0 >"$r/libvirt-version.txt"
echo 10.0.13 >"$r/qemu-version.txt"
echo 'AMD EPYC 7R32' >"$r/cpu-model.txt"
printf '%s' '` + pods + `' >"$r/pods.json"
for w in worker-a worker-b; do
  printf 'dep\ttags.cncf.io/container-device-interface\tv1.1.0\n' >"$r/containerd-$w.txt"
  printf 'dravoip-event {"process": "P-%s", "kind": "self-check", "data": {}}\n' "$w" >"$r/dra-voip-node-$w.log"
done`
}

// The record holds whatever state the relays are in: their state is the
// case judge's to read, and look adds no observation of it.
func TestLabLookRelayStates(t *testing.T) {
	root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	relay := func(name, phase, state string) string {
		return `{"kind": "Pod", "metadata": {"name": "` + name + `", "labels": {"app.kubernetes.io/name": "voip-relay"}},
  "status": {"phase": "` + phase + `", "containerStatuses": [{"name": "relay", "image": "localhost/dra-voip/voip-relay:c0ffee", ` + state + `}]}}`
	}
	pods := `{"items": [` + relay("relay-1", "Failed", `"imageID": "localhost/dra-voip/voip-relay@sha256:44", "state": {"terminated": {"exitCode": 1}}`) + `,
  ` + relay("relay-m17", "Pending", `"imageID": "", "state": {"waiting": {"reason": "ContainerCreating"}}`) + `,
  ` + relay("scratch-1", "Running", `"imageID": "localhost/dra-voip/voip-relay@sha256:33", "restartCount": 5, "state": {"waiting": {"reason": "CrashLoopBackOff"}}`) + `]}`
	labfake.WriteFiles(t, labBuild(t, state, stage))
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(pods) + "\n"})
	var r g1.VariantRun
	t.Setenv("HOME", t.TempDir())
	lock, err := labctl.Lock("g3run", state)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&labRun{root: root, state: state, stage: stage, lock: lock}).look(t.Context(), &r, dir); err != nil {
		t.Fatalf("look: %v, want the record to hold", err)
	}
	if len(r.Observations) != 0 {
		t.Errorf("look added observations %+v, want none", r.Observations)
	}
	for _, ref := range []string{"localhost/dra-voip/voip-relay@sha256:44", "localhost/dra-voip/voip-relay@sha256:33"} {
		if !slices.ContainsFunc(r.Build.Images, func(im runjson.Image) bool { return im.Ref == ref }) {
			t.Errorf("images %+v, want %s, which a relay ran", r.Build.Images, ref)
		}
	}
}

// A worker whose VM did not answer is not in the record, and look keeps
// the list of such workers that g3.sh wrote.
func TestLabLookSkipped(t *testing.T) {
	root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	labfake.WriteFiles(t, labBuild(t, state, stage))
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(`{"items": []}`) + `
rm "$r/containerd-worker-a.txt" "$r/dra-voip-node-worker-a.log"
echo 'worker-a 10.78.0.11' >"$r/skipped.txt"
`})
	var r g1.VariantRun
	t.Setenv("HOME", t.TempDir())
	lock, err := labctl.Lock("g3run", state)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&labRun{root: root, state: state, stage: stage, lock: lock}).look(t.Context(), &r, dir); err != nil {
		t.Fatalf("look: %v, want the record to hold", err)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "record-skipped" }) {
		t.Errorf("files %+v, want record-skipped", r.Files)
	}
}

// A failed step of g3.sh record, such as g2_record's, still leaves the
// cluster, Pods and images it recorded in the run, and the host's CPU model.
func TestLabLookFailedRecord(t *testing.T) {
	root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	labfake.WriteFiles(t, labBuild(t, state, stage))
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(controllerPod) + "\nexit 1\n"})
	r := g1.VariantRun{Environment: "lab"}
	t.Setenv("HOME", t.TempDir())
	lock, err := labctl.Lock("g3run", state)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&labRun{root: root, state: state, stage: stage, lock: lock}).look(t.Context(), &r, dir); err == nil {
		t.Error("look: no error, want g3.sh's")
	}
	if len(r.Cluster) == 0 {
		t.Errorf("cluster %q, want record/cluster.json's", r.Cluster)
	}
	if model, _ := g0a.CPUModel(); r.CPUModel != model {
		t.Errorf("CPU model: got %q, want %q", r.CPUModel, model)
	}
	if !slices.ContainsFunc(r.Build.Images, func(im runjson.Image) bool { return im.Ref == "localhost/dra-voip/voip-controller@sha256:11" }) {
		t.Errorf("images %+v, want voip-controller's", r.Build.Images)
	}
}

// The run names the lab host's kernel and platform. A record without one of
// them fails look, and the run then has none of them but keeps the rest.
func TestLabLookHost(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"recorded", "", ""},
		{"no QEMU version", `: >"$r/qemu-version.txt"`, "qemu-version.txt is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, stage := t.TempDir(), t.TempDir(), t.TempDir()
			labfake.WriteFiles(t, labBuild(t, state, stage))
			labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(controllerPod) + "\n" + tc.script + "\n"})
			t.Setenv("HOME", t.TempDir())
			lock, err := labctl.Lock("g3run", state)
			if err != nil {
				t.Fatal(err)
			}
			var r g1.VariantRun
			err = (&labRun{root: root, state: state, stage: stage, lock: lock}).look(t.Context(), &r, t.TempDir())
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("look: %v, want %q", err, tc.want)
				}
				if r.Build.Platform != nil || slices.ContainsFunc(r.Build.Kernels, func(k runjson.Kernel) bool { return k.Host == "lab-host" }) {
					t.Errorf("platform %+v, kernels %+v, want none of the lab host", r.Build.Platform, r.Build.Kernels)
				}
				if len(r.Cluster) == 0 || len(r.CDI.Containerd) != 2 {
					t.Errorf("cluster %q, containerd %v, want the cluster's and both workers'", r.Cluster, r.CDI.Containerd)
				}
				return
			}
			host := runjson.Kernel{Host: "lab-host", Role: "lab-host", Release: "6.12.88"}
			platform := runjson.Platform{Libvirt: "11.3.0", QEMU: "10.0.13", CPUModel: "AMD EPYC 7R32"}
			if err != nil || !slices.Contains(r.Build.Kernels, host) || r.Build.Platform == nil || *r.Build.Platform != platform {
				t.Errorf("look: %v, kernels %+v, platform %+v; want %+v and %+v", err, r.Build.Kernels, r.Build.Platform, host, platform)
			}
		})
	}
}

// A record that g3.sh left without pods.json fails look, though g3.sh
// record itself succeeded.
func TestLabLookMissingRecord(t *testing.T) {
	root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	labfake.WriteFiles(t, labBuild(t, state, stage))
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(controllerPod) + "\nrm \"$r/pods.json\"\n"})
	var r g1.VariantRun
	t.Setenv("HOME", t.TempDir())
	lock, err := labctl.Lock("g3run", state)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&labRun{root: root, state: state, stage: stage, lock: lock}).look(t.Context(), &r, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("look: %v, want %v", err, fs.ErrNotExist)
	}
}

// After a G2 install, look reads record/g2 with g1's NoteG2 and the
// build's image records; a g2.cfg that is not the stage's voids the
// record, and the rest is still read.
func TestLabLookG2(t *testing.T) {
	g2, err := filepath.Abs(filepath.Join("..", "..", "..", "g1", "testdata", "g2record"))
	if err != nil {
		t.Fatal(err)
	}
	executorID, relayID, postgresID := strings.Repeat("e", 64), strings.Repeat("d", 64), strings.Repeat("f", 64)
	for _, tc := range []struct {
		name, script, want string
		noRecord           bool
		variant            bool // g2 is the variant's
	}{
		{name: "the stage's g2.cfg"},
		{name: "a variant with g2", variant: true},
		{name: "another g2.cfg", script: `echo 0000 >"$r/g2/stage-g2.cfg.sha256"`, want: "g2.cfg has SHA-256 9b556819", noRecord: true},
		{name: "an image without an ID", script: `rm "$r/images-worker-b.json"`, want: ".id: is required"},
		{name: "image IDs that are not JSON", script: `echo x >"$r/images-worker-b.json"`, want: "images-worker-b.json: invalid character"},
		{name: "a tag with another image on worker-b", script: `sed s/` + executorID + `/` + postgresID + `/ "$r/images-worker-a.json" >"$r/images-worker-b.json"`,
			want: "images-worker-b.json: localhost/dra-voip/voip-kamailio-executor:5f57207c0f0c is " + postgresID + ", but " + executorID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			labfake.WriteFiles(t, labBuild(t, state, stage))
			labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(`{"items": []}`) + `
cp "` + g2 + `/pods.json" "$r/pods.json"
cp -R "` + g2 + `/record/g2" "$r/g2"
cp -R "` + g2 + `/record/g2" "$r/g2-start"
echo '{"images": [{"id": "sha256:` + executorID + `", "repoTags": ["localhost/dra-voip/voip-kamailio-executor:5f57207c0f0c"]},
  {"id": "sha256:` + relayID + `", "repoTags": ["localhost/dra-voip/voip-relay:5f57207c0f0c"]}]}' >"$r/images-worker-a.json"
echo '{"images": [{"id": "sha256:` + postgresID + `", "repoTags": ["localhost/dra-voip/postgres:17.12-alpine"]}]}' >"$r/images-worker-b.json"
` + tc.script + "\n"})
			var r g1.VariantRun
			t.Setenv("HOME", t.TempDir())
			lock, err := labctl.Lock("g3run", state)
			if err != nil {
				t.Fatal(err)
			}
			l := &labRun{root: root, state: state, stage: stage, install: []string{"g2"}, lock: lock}
			if tc.variant {
				r.Variant = "one"
				l.install, l.variantInstall = nil, map[string][]string{"one": {"g2"}}
			}
			err = l.look(t.Context(), &r, dir)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("look: %v, want %q", err, tc.want)
			}
			if len(r.Cluster) == 0 || len(r.CDI.Containerd) != 2 {
				t.Errorf("cluster %s, containerd %v; want both workers' record", r.Cluster, r.CDI.Containerd)
			}
			if got := r.Kamailio != nil && r.G2 != nil; got == tc.noRecord {
				t.Errorf("kamailio %+v, g2 %+v; want them unless g2.cfg is not the stage's", r.Kamailio, r.G2)
			}
			// The config ID in the build's record of the Kamailio it pulled.
			if k := r.Kamailio; k != nil && k.Image != "sha256:2bf345ca641c467474ec150d7d7d6ee22490220b3c0ba453dce636f6bd58d436" {
				t.Errorf("kamailio.image %s, want the config ID sha256:2bf345ca..", k.Image)
			}
		})
	}
}

// labcap's captures are listed in the run, and one that is missing, was
// not ended or lost packets voids the record. A worker without a block has
// none, and a driver outside test/e2e/g2 needs none.
func TestLabLookCaptures(t *testing.T) {
	const whole = `{"Stop": {"Signaled": true, "DropsKnown": true}}`
	names := []string{"relay-worker-a", "relay-worker-b", "bridge"}
	// RTPengine's reply to a delete on the lab, in three IP fragments.
	reply, err := os.ReadFile("testdata/delete-reply.pcap")
	if err != nil {
		t.Fatal(err)
	}
	c := g3.Case{LabDriver: "test/e2e/g2/m17.sh", Variants: []g3.Variant{{Name: "run"}, {Name: "g0run", Driver: "test/e2e/g3/d08lab.sh"}}}
	for _, tc := range []struct {
		name, file, content string
		noINVITE            bool
		blocksOn            string
		ng                  []string // the NG datagrams instead of three with two cookies
		want                string
	}{
		{name: "whole"},
		{name: "no capture on worker-b, both blocks on worker-a", file: "capture/relay-worker-b.pcap", blocksOn: "worker-a"},
		{name: "no capture on worker-a, both blocks on worker-a", file: "capture/relay-worker-a.pcap", blocksOn: "worker-a",
			want: "relay-worker-a.pcap: no such file"},
		{name: "no bridge", file: "capture/bridge.pcap", want: "bridge.pcap: no such file"},
		{name: "no call on the bridge", noINVITE: true, ng: []string{}},
		{name: "a call without an NG command", ng: []string{}, want: "calls and no NG command"},
		{name: "a call with a datagram that is no NG command", ng: []string{"1_1 x"}, want: "calls and no NG command"},
		// M18's keys variant sends a gate such a command, and places no call.
		{name: "commands with a key twice, without calls", noINVITE: true, ng: []string{"1_1 d1:a1:b1:a1:ce", "1_2 d1:a1:b1:a1:ce"}},
		{name: "no tcpdump version", file: "capture/tcpdump-version.txt", want: "tcpdump-version.txt: no such file"},
		{name: "a tcpdump version that cannot be read", file: "capture/tcpdump-version.txt", content: "x", want: "no tcpdump or libpcap version"},
		{name: "no EndpointOwnerships", file: "endpointownerships.json", want: "endpointownerships.json: no such file"},
		{name: "no capture on worker-b", file: "capture/relay-worker-b.pcap", want: "relay-worker-b.pcap: no such file"},
		{name: "a lost packet", file: "capture/relay-worker-a.json", content: `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 1}}`,
			want: "the relay-worker-a capture's tcpdump exited 0, signaled true, with kernel drops 1"},
		{name: "a reply in fragments", file: "capture/relay-worker-a.pcap", content: string(reply)},
		{name: "a reply's first fragment alone", file: "capture/relay-worker-a.pcap", content: string(reply[:1554]),
			want: "the relay-worker-a capture has 0 datagrams cut short and 1 fragments dropped"},
		{name: "not ended", file: "labcap.exit", want: `labcap's exit status is "", not 0`},
	} {
		for _, v := range c.Variants {
			t.Run(tc.name+"/"+v.Name, func(t *testing.T) {
				root, state, stage, dir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
				labfake.WriteFiles(t, labBuild(t, state, stage))
				labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\n" + record(`{"items": []}`) + "\n",
					filepath.Join(dir, "labcap.exit"):                    "0\n",
					filepath.Join(dir, "capture", "tcpdump-version.txt"): "tcpdump version 4.99.5\nlibpcap version 1.10.5 (with TPACKET_V3)\n",
					filepath.Join(dir, "endpointownerships.json"): `{"items": [{"spec": {"blocks": [
						{"name": "b-1", "advertisedIP": "10.77.0.11", "gateIngress": {"port": 16400}}]}}]}`,
					filepath.Join(dir, "injections", "faults.json"):        `[{"id": "bye-b", "readings": "bye-b-readings"}]`,
					filepath.Join(dir, "injections", "bye-b.readings.txt"): "1 2\n"})
				var udps []capture.UDP
				// The second is the first sent again, as Kamailio does.
				sip := []string{"INVITE c1", "INVITE c1", "INVITE c2", "BYE c1", "OPTIONS o1"}
				if tc.noINVITE {
					sip = sip[3:]
				}
				for _, s := range sip {
					method, id, _ := strings.Cut(s, " ")
					udps = append(udps, capture.UDP{At: time.Unix(1, 0), Src: netip.MustParseAddrPort("10.77.0.21:5060"),
						Dst: netip.MustParseAddrPort("10.77.0.10:5060"), Payload: fmt.Appendf(nil, "%s sip:ua-b@10.77.0.10 SIP/2.0\r\n"+
							"Via: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bK1\r\nFrom: <sip:ua-a@10.77.0.21>;tag=a\r\nTo: <sip:ua-b@10.77.0.10>\r\n"+
							"Call-ID: %s\r\nCSeq: 1 %[1]s\r\nContent-Length: 0\r\n\r\n", method, id)})
				}
				ng := tc.ng
				if ng == nil {
					// The second is the first sent again.
					ng = []string{"1_1 d7:command5:offere", "1_1 d7:command5:offere", "1_2 d7:command6:answere"}
				}
				kam, gate := netip.MustParseAddrPort("10.77.0.10:40000"), netip.MustParseAddrPort("10.77.0.11:16400")
				for _, s := range ng {
					udps = append(udps, capture.UDP{At: time.Unix(2, 0), Src: kam, Dst: gate, Payload: []byte(s)})
				}
				// None of these is a command from Kamailio to the gate.
				other := []byte("9_9 d7:command4:pinge")
				udps = append(udps, capture.UDP{At: time.Unix(2, 0), Src: gate, Dst: kam, Payload: other},
					capture.UDP{At: time.Unix(2, 0), Src: netip.MustParseAddrPort("10.77.0.21:40000"), Dst: gate, Payload: other},
					capture.UDP{At: time.Unix(2, 0), Src: kam, Dst: netip.MustParseAddrPort("10.77.0.11:16401"), Payload: other})
				for _, n := range names {
					labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "capture", n+".json"): whole})
					pcaptest.WriteUDP(t, filepath.Join(dir, "capture", n+".pcap"), udps)
				}
				switch {
				case tc.content != "":
					labfake.WriteFiles(t, map[string]string{filepath.Join(dir, tc.file): tc.content})
				case tc.file != "":
					if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("HOME", t.TempDir())
				c.BlocksOn = tc.blocksOn
				l := newLabRun(root, state, stage, c)
				var err error
				if l.lock, err = labctl.Lock("g3run", state); err != nil {
					t.Fatal(err)
				}
				var r g1.VariantRun
				r.Variant = runjson.Variant(v.Name)
				want := tc.want
				if v.Driver != "" {
					want = ""
				}
				err = l.look(t.Context(), &r, dir)
				if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
					t.Fatalf("look: %v, want %q", err, want)
				}
				if len(r.Injections) != 1 || r.Injections[0].ID != "bye-b" {
					t.Errorf("run.json has injections %+v, want bye-b", r.Injections)
				}
				var calls []string
				if v.Driver == "" && !tc.noINVITE {
					calls = []string{"c1", "c2"}
				}
				tools := runjson.Tools{Go: r.Build.Tools.Go, ContainerRuntime: r.Build.Tools.ContainerRuntime}
				if v.Driver == "" {
					tools.Tcpdump, tools.Libpcap = "4.99.5", "1.10.5"
				}
				if err == nil && r.Build.Tools != tools {
					t.Errorf("run.json has tools %+v, want %+v", r.Build.Tools, tools)
				}
				if err == nil && (!slices.Equal(r.Resolved.CallIDs, calls) || r.Events.Calls != len(calls)) {
					t.Errorf("run.json has calls %v (%d), want %v", r.Resolved.CallIDs, r.Events.Calls, calls)
				}
				cookies := 2
				if v.Driver != "" || len(ng) == 0 {
					cookies = 0
				}
				if err == nil && r.Events.NGCommands != cookies {
					t.Errorf("run.json has %d NG commands, want %d", r.Events.NGCommands, cookies)
				}
				for _, n := range names {
					listed := slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.Path == runjson.RelPath("capture/"+n+".pcap") })
					noBlock := tc.blocksOn != "" && strings.HasPrefix(n, "relay-") && n != "relay-"+tc.blocksOn
					if err == nil && listed != (v.Driver == "" && !noBlock) {
						t.Errorf("run.json lists %s.pcap: %t", n, listed)
					}
				}
			})
		}
	}
}

// g3.sh record reads each worker's VM at its Node's address: after D13's
// transfer Node worker-a is worker-c at 10.78.0.13, and worker-a's own VM
// is off. A VM that does not answer, here cp's and worker-b's, is named
// in skipped.txt once and not read. A Pod list that previous-logs.sh
// cannot read, here one without items, does not end the record.
func TestLabRecordSkips(t *testing.T) {
	kubectl := `case "$*" in
*"get node worker-a -o jsonpath"*) echo 10.78.0.13 ;;
*"get node worker-b -o jsonpath"*) echo 10.78.0.12 ;;
*"get nodes -o jsonpath"*) printf 'cp 10.78.0.10\nworker-a 10.78.0.13\nworker-b 10.78.0.12\n' ;;
*kube-apiserver*) echo '{"items": [{"spec": {"containers": [{"command": ["kube-apiserver"]}]}}]}' ;;
*"get node "*) echo '{"metadata": {"labels": {}}, "status": {}}' ;;
*"-o name"*) echo pod/node ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "builds", "b1", "build.json"): "{}",
		filepath.Join(bin, "ssh"): "#!/bin/sh\necho \"ssh $*\" >>" + calls +
			"\ncase \"$*\" in *dravoip@10.78.0.1[012]\\ *) exit 255 ;; esac\ncat >/dev/null\n",
		filepath.Join(bin, "virsh"): "#!/bin/sh\nprintf 'Using library: libvirt 11.3.0\\nRunning hypervisor: QEMU 10.0.13\\n'\n",
	})
	out := t.TempDir()
	labfake.WriteFiles(t, map[string]string{filepath.Join(out, "install.txt"): "hold-relay blocks=1\n"})
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), "record", stage, out)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("g3.sh record: %v\n%s", err, b)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "record", "skipped.txt")); string(b) != "cp 10.78.0.10\nworker-b 10.78.0.12\n" {
		t.Errorf("skipped.txt is %q, want cp and worker-b", b)
	}
	host, err := g1.ReadLabHost(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(out, "record", name)) })
	if err != nil || host.Platform.Libvirt != "11.3.0" || host.Platform.QEMU != "10.0.13" {
		t.Errorf("lab host %+v (%v), want libvirt 11.3.0 and QEMU 10.0.13", host, err)
	}
	for f, want := range map[string]bool{"containerd-worker-a.txt": true, "containerd-worker-b.txt": false, "images-worker-a.json": true, "images-worker-b.json": false, "cluster.json": true, "g2": false} {
		if _, err := os.Stat(filepath.Join(out, "record", f)); (err == nil) != want {
			t.Errorf("record/%s: %v, want it there %v", f, err, want)
		}
	}
	b, _ := os.ReadFile(calls)
	if n := strings.Count(string(b), "dravoip@10.78.0.13 -- sudo sh -s"); n != 2 {
		t.Errorf("g3.sh record read worker-a's VM at 10.78.0.13 %d times, want 2 (settings and containerd):\n%s", n, b)
	}
}

// A lab run's drops, such as those of BYEs, are injections of its run.json
// after those it has, with their records and readings among its files. A
// file that is cut, or a drop without its readings, is an error.
func TestNoteDrops(t *testing.T) {
	const faults = `[{"id": "bye-b", "kind": "sip-drop", "host": "lab-host", "rule": "drop", "observed": true, "readings": "bye-b-readings", "nftCounter": {"before": 0, "after": 7}},
{"id": "bye-b-off", "kind": "unblock", "host": "lab-host", "rule": "count", "observed": true, "readings": "bye-b-off-readings"}]`
	readings := map[string]string{"bye-b.readings.txt": "1 2\n", "bye-b-off.readings.txt": "3 4\n"}
	for _, tc := range []struct {
		name, sub, faults, lost string
		injections, files       int
		err                     string
	}{
		{"none", "", "", "", 0, 0, ""},
		{"whole", "", faults, "", 2, 3, ""},
		{"whole, of cut_ua", "cut", faults, "", 2, 3, ""},
		{"cut", "", faults[:len(faults)-9], "", 0, 0, "injections/faults.json: "},
		{"cut, of cut_ua", "cut", faults[:len(faults)-9], "", 0, 0, "cut/injections/faults.json: "},
		{"no readings of a drop", "", faults, "bye-b.readings.txt", 2, 2, "bye-b.readings.txt: no such file"},
		{"no readings of a drop, of cut_ua", "cut", faults, "bye-b.readings.txt", 2, 2, "bye-b.readings.txt: no such file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.faults != "" {
				files := map[string]string{filepath.Join(dir, tc.sub, "injections", "faults.json"): tc.faults}
				for name, text := range readings {
					if name != tc.lost {
						files[filepath.Join(dir, tc.sub, "injections", name)] = text
					}
				}
				labfake.WriteFiles(t, files)
			}
			r := g1.VariantRun{Run: runjson.Run{Injections: []runjson.Injection{{ID: "fault-point-1"}}}}
			err := noteDrops(&r, dir)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("noteDrops() = %v, want %q", err, tc.err)
			}
			if len(r.Injections) != 1+tc.injections || r.Injections[0].ID != "fault-point-1" || len(r.Files) != tc.files {
				t.Fatalf("injections %+v and files %+v, want %d after the first and %d files", r.Injections, r.Files, tc.injections, tc.files)
			}
			if tc.injections == 0 {
				return
			}
			if in := r.Injections[1]; in.Kind != "sip-drop" || in.Rule != "drop" || in.NFTCounter == nil || in.NFTCounter.After != 7 {
				t.Errorf("injection %+v, want the sip-drop with its rule and count", in)
			}
			for _, in := range r.Injections[1:] {
				listed := slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == in.Readings && f.Kind == "observer-readings" })
				if want := string(in.ID)+".readings.txt" != tc.lost; listed != want {
					t.Errorf("readings %s listed %v, want %v", in.Readings, listed, want)
				}
			}
		})
	}
}

// g3.sh record after a g2 install also writes the G2 path's record, from
// Kamailio's container, the API and each worker that answers: here
// cp and worker-a, whose Node has worker-c's address, and not worker-b.
// It stops kubelet only after its last API read. A failed read, probe,
// journal read, state.db copy or Node address, or an empty address,
// fails the record after the other reads, as does a RelayEpoch whose
// claim UID is not a UID, whose journal it does not read. So does a read
// of Kamailio's Pod that finds none with a status, or two. It keeps the
// Pod's UID and the restart count and container IDs of its kamailio
// container, not the executor's, from before and after its logs. It takes
// the journal and the relay's log that a driver kept, and reads those whose
// copy is empty.
func TestLabRecordG2(t *testing.T) {
	const pending = `{"metadata": {"uid": "u0"}, "status": {}}`
	// Container cN runs after N-1 restarts.
	pod := func(uid string, restarts int) string {
		last := "{}"
		if restarts > 0 {
			last = fmt.Sprintf(`{"terminated": {"containerID": "c%d"}}`, restarts)
		}
		return fmt.Sprintf(`{"metadata": {"uid": %q}, "status": {"containerStatuses": [{"name": "executor", "restartCount": 3, "containerID": "e4"},
{"name": "kamailio", "restartCount": %d, "containerID": "c%d", "lastState": %s}]}}`, uid, restarts, restarts+1, last)
	}
	// reads are the Kamailio Pods before and after the logs, and what
	// kamailio-restarts.txt then holds, or "" if it cannot be written.
	type reads struct{ before, after, counts string }
	once := reads{pod("u1", 0), pod("u1", 0), "u1 0 c1 -\nu1 0 c1 -\n"}
	for _, tc := range []struct {
		name      string
		kamailio  reads
		fail      string // a kubectl call that fails, or the third get pods -A
		probeExit int    // after SIGTERM
		sshFail   string // an ssh command that fails
		badUID    bool   // three more RelayEpochs on worker-a have claim UIDs with ;id
		cpNoIP    bool   // cp's Node has no InternalIP
	}{
		{"restarted", reads{pending + "," + pod("u1", 1), pod("u1", 1), "u1 1 c2 c1\nu1 1 c2 c1\n"}, "", 0, "", false, false},
		{"restarted during the logs", reads{pod("u1", 0), pod("u1", 1), "u1 0 c1 -\nu1 1 c2 c1\n"}, "", 0, "", false, false},
		{"a new Pod during the logs", reads{pod("u1", 0), pod("u2", 0), "u1 0 c1 -\nu2 0 c1 -\n"}, "", 0, "", false, false},
		{"no Kamailio Pod", reads{"", "", "\n\n"}, "", 0, "", false, false},
		{"no Kamailio status before the logs", reads{pending, pod("u1", 0), "\nu1 0 c1 -\n"}, "", 0, "", false, false},
		{"two Kamailio Pods after the logs", reads{pod("u1", 0), pod("u1", 0) + "," + pod("u2", 0), "u1 0 c1 -\n\n"}, "", 0, "", false, false},
		{"restart counts not written", reads{pod("u1", 0), pod("u1", 0), ""}, "", 0, "", false, false},
		{"failed read", once, "get controlterms", 0, "", false, false},
		{"failed read of the Events", once, "get events -n kamailio", 0, "", false, false},
		{"failed read of the Pods", once, "third get pods -A", 0, "", false, false},
		{"failed read of a relay's log", once, "logs -n voip-ns1 relay-1 -c relay", 0, "", false, false},
		{"failed read of Kamailio's settings", once, "-- sh -c", 0, "", false, false},
		{"failed read of KubeVoIP's objects", once, "get -n kubevoip", 0, "", false, false},
		{"failed read of a KubeVoIP log", once, "logs -n kubevoip node", 0, "", false, false},
		{"failed read of kube-proxy's log", once, "logs -n kube-system", 0, "", false, false},
		{"failed read of kube-proxy's metrics", once, "", 0, "/metrics", false, false},
		{"failed probe", once, "", 1, "", false, false},
		{"failed read of the image IDs", once, "", 0, "sudo crictl images -o json", false, false},
		{"failed read of dra-voip-node's log", once, "--all-containers", 0, "", false, false},
		{"failed journal read", once, "", 0, "ng.journal", false, false},
		{"failed state.db copy", once, "", 0, "cat /var/lib/dra-voip/state.db", false, false},
		{"claim UID not a UID", once, "", 0, "", true, false},
		{"no address of cp", once, "get node cp -o jsonpath", 0, "", false, false},
		{"empty address of cp", once, "", 0, "", false, true},
		{"untracked", once, "", 0, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const uid, kept, empty = "0f6c2a1e-8b3d-4c5e-9a7f-1d2e3f405162", "1f6c2a1e-8b3d-4c5e-9a7f-1d2e3f405162", "2f6c2a1e-8b3d-4c5e-9a7f-1d2e3f405162"
			// The last two epochs are of the owner before a transfer: to another
			// machine under worker-a's name, and to another Node.
			const before = "3f6c2a1e-8b3d-4c5e-9a7f-1d2e3f405162"
			const moved = "4f6c2a1e-8b3d-4c5e-9a7f-1d2e3f405162"
			epochs := `{"spec": {"node": "worker-a", "claimUID": "` + uid + `", "block": "b1", "incarnation": 2}}, {"spec": {"node": "worker-b", "claimUID": "u2"}}`
			for _, u := range []string{kept, empty} {
				epochs += `, {"spec": {"node": "worker-a", "claimUID": "` + u + `"}}`
			}
			epochs += `, {"spec": {"node": "worker-a", "claimUID": "` + before + `", "block": "b0", "incarnation": 1}},
				{"spec": {"node": "worker-a", "claimUID": "` + moved + `", "block": "b2", "incarnation": 1}}`
			if tc.badUID {
				epochs += `, {"spec": {"node": "worker-a", "claimUID": "` + uid + `;id"}}, {"spec": {"node": "worker-a", "claimUID": "id;` + uid + `"}}`
				// As long as a UID.
				epochs += `, {"spec": {"node": "worker-a", "claimUID": "` + uid[:31] + `;id$("}}`
			}
			// relay-1's container ran, relay-2's never did, and relay-3's is
			// on the VM that does not answer. A driver kept relay-4's log.
			relay := `{"metadata": {"namespace": "voip-ns1", "name": "relay-%d"}, "spec": {"nodeName": "worker-%s"},
"status": {"containerStatuses": [{"name": "relay"%s}]}}`
			relays := fmt.Sprintf(relay+","+relay+","+relay+","+relay, 1, "a", `, "containerID": "c1"`, 2, "a", "", 3, "b", `, "containerID": "c3"`, 4, "a", `, "containerID": "c4"`)
			kubectl := "case \"$*\" in\n"
			if tc.fail != "" {
				kubectl += `*"` + tc.fail + `"*) exit 1 ;;` + "\n"
			}
			if tc.cpNoIP {
				kubectl += `*"get node cp -o jsonpath"*) ;;` + "\n"
			}
			kubectl += `*"get node cp -o jsonpath"*) echo 10.78.0.10 ;;
*"get node worker-a -o jsonpath"*) echo 10.78.0.13 ;;
*"get node worker-b -o jsonpath"*) echo 10.78.0.12 ;;
*"get nodes -o jsonpath"*) printf 'cp 10.78.0.10\nworker-a 10.78.0.13\nworker-b 10.78.0.12\n' ;;
*kube-apiserver*) echo '{"items": [{"spec": {"containers": [{"command": ["kube-apiserver"]}]}}]}' ;;
*"get node "*) echo '{"metadata": {"labels": {}}, "status": {}}' ;;
*"-- cat /cfg/g2.cfg") echo debug=2 ;;
*"-- sh -c"*" _ core.debug") printf 'core.debug\t2 \n' ;;
*"-- cat /etc/kamailio/dra-voip/ua.list") echo ua ;;
*"-- kamailio -c -f /cfg/g2.cfg -M 16") echo 'config file ok' >&2 ;;
*"-c kamailio --previous") echo previous ;;
*"-c kamailio") echo kamailio ;;
*"-c executor") echo executor ;;
*"get pods -n kamailio"*) if [ "$(grep -c "get pods -n kamailio" "$LAB_STATE/calls")" = 1 ]; then echo '{"items": [` + tc.kamailio.before + `]}'
  else echo '{"items": [` + tc.kamailio.after + `]}'; fi ;;
*"get events -n kamailio"*) echo events ;;
*"get pods -A -o json"*) [ "` + tc.fail + `$(grep -c "get pods -A" "$LAB_STATE/calls")" != "third get pods -A3" ] || exit 1
  echo '{"items": [` + relays + `]}' ;;
*"-n voip-ns1 relay-1 -c relay") echo relay-1 ;;
*"get relayepochs"*) echo '{"items": [` + epochs + `]}' ;;
*"get endpointownerships"*) echo '{"items": [
  {"spec": {"owners": [{"incarnation": 1}, {"nodeName": "worker-a", "incarnation": 2}], "blocks": [{"name": "b0"}, {"name": "b1"}]}},
  {"spec": {"owners": [{"incarnation": 1}, {"nodeName": "worker-d", "incarnation": 2}], "blocks": [{"name": "b2"}]}}]}' ;;
*"get setauthorities"*) echo sets ;;
*"get controlterms"*) echo terms ;;
*"-o name"*) echo pod/node ;;
*"get pods -n kubevoip -o json") echo '{"items": [{"metadata": {"name": "node"}, "status": {"containerStatuses": [{"containerID": "c1"}]}},
  {"metadata": {"name": "waits"}, "status": {"containerStatuses": [{}]}}]}' ;;
*"logs -n kubevoip waits") exit 1 ;;
*"logs -n kube-system -l k8s-app=kube-proxy --prefix --tail=-1") echo synced ;;
*) echo '{}' ;;
esac
`
			env, calls := labfake.Lab(t, kubectl)
			state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
			bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
			sum := fmt.Sprintf("%x", sha256.Sum256([]byte("db")))
			// sleep waits for the probes that start: cp's needs its address.
			noCP := tc.fail == "get node cp -o jsonpath" || tc.cpNoIP
			started := 4
			if noCP {
				started = 3
			}
			sshFail := ""
			if tc.sshFail != "" {
				sshFail = "case \"$*\" in *\"" + tc.sshFail + "\") exit 1 ;; esac\n"
			}
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(state, "builds", "b1", "build.json"): "{}",
				filepath.Join(stage, "chart", "files", "g2.cfg"):   "cfg\n",
				// A probe that ends with its final line a little after
				// SIGTERM, and without it after 5 s.
				filepath.Join(stage, "bin", "probe"): "#!/bin/bash\ntrap '/bin/sleep 0.3; echo final >>\"$4\"; exit " + strconv.Itoa(tc.probeExit) +
					"' TERM\necho host >\"$4\"\n" +
					"echo \"probe $*\" >>" + calls + "\nfor _ in {1..100}; do /bin/sleep 0.05; done\nexit 1\n",
				filepath.Join(bin, "sleep"): "#!/bin/bash\nfor _ in {1..100}; do (($(grep -c ^probe " + calls + ") < " + strconv.Itoa(started) + ")) || break; /bin/sleep 0.05; done\n" +
					"echo \"sleep $*\" >>" + calls + "\n",
				// record goes on without the host's libvirt.
				filepath.Join(bin, "virsh"): "#!/bin/sh\nexit 1\n",
				filepath.Join(bin, "ssh"): "#!/bin/sh\necho \"ssh $*\" >>" + calls + "\ncase \"$*\" in *dravoip@10.78.0.1[12]\\ *) exit 255 ;; esac\n" +
					sshFail +
					"case \"$*\" in *ng.journal) echo \"journal $*\" ;; *proxyMode*) echo iptables ;; *\"cat /var/lib/dra-voip/state.db\") printf db ;;\n" +
					"*\"sha256sum /var/lib/dra-voip/state.db\") echo \"" + sum + "  /var/lib/dra-voip/state.db\" ;; esac\ncat >/dev/null\n",
			})
			out := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(out, "install.txt"): "g2 seed=7 kubevoip blocks=1\n",
				filepath.Join(out, "record", "journal-worker-a-"+kept+".ng.journal"):  "kept",
				filepath.Join(out, "record", "journal-worker-a-"+empty+".ng.journal"): "",
				filepath.Join(out, "record", "relay-voip-ns1-relay-4.log"):            "kept", filepath.Join(out, "record", "relay-voip-ns1-relay-1.log"): ""})
			if tc.name == "untracked" {
				// Kamailio's g2.cfg is that of OUT/chart, not the stage's.
				labfake.WriteFiles(t, map[string]string{filepath.Join(out, "install.txt"): "g2 rollback untracked seed=7\n",
					filepath.Join(out, "chart", "files", "g2.cfg"): "cfg\n", filepath.Join(stage, "chart", "files", "g2.cfg"): "stage\n"})
			}
			if tc.kamailio.counts == "" {
				if err := os.MkdirAll(filepath.Join(out, "record", "g2", "logs", "kamailio-restarts.txt"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), "record", stage, out)
			cmd.Env = append(os.Environ(), env...)
			b, err := cmd.CombinedOutput()
			uncounted := len(strings.Fields(tc.kamailio.counts)) != 8
			if failed := uncounted || tc.fail != "" || tc.probeExit != 0 || tc.sshFail != "" || tc.badUID || tc.cpNoIP; (err != nil) != failed {
				t.Errorf("g3.sh record: %v, want an error %v\n%s", err, failed, b)
			}
			if _, err := os.Stat(filepath.Join(out, "record", "pods.json")); err != nil {
				t.Error(err)
			}
			g2 := filepath.Join(out, "record", "g2")
			want := map[string]string{
				"kamailio/g2.cfg": "debug=2\n", "kamailio/cfg-get.txt": "core.debug\t2 \n", "kamailio/ua.list": "ua\n", "logs/kamailio-check.log": "config file ok\n",
				"stage-g2.cfg.sha256": fmt.Sprintf("%x\n", sha256.Sum256([]byte("cfg"))), "logs/kamailio.log": "kamailio\n",
				"logs/executor.log": "executor\n", "logs/kamailio-restarts.txt": tc.kamailio.counts, "setauthorities.json": "sets\n", "relayepochs.json": "",
				"journal-worker-a-" + uid + ".ng.journal": "journal -F none", "journal-worker-a-" + empty + ".ng.journal": "journal -F none",
				"journal-worker-a-" + kept + ".ng.journal": "kept", "state-worker-a.db": "db", "state-worker-a.db.sha256": sum + "\n",
				"clock/probe-cp.txt": "host\nfinal\n", "clock/probe-worker-a.txt": "host\nfinal\n",
				"clock/probe-ua-1.txt": "host\nfinal\n", "clock/probe-ua-2.txt": "host\nfinal\n",
				"events.json": "events\n", "logs/relay-voip-ns1-relay-1.log": "relay-1\n", "logs/relay-voip-ns1-relay-4.log": "kept",
				"../kubevoip/objects.json": "{}\n", "../kubevoip/node.log": "{}\n",
				"../kubevoip/kube-proxy.log": "synced\n", "../kube-proxy-worker-a.txt": "iptables\n",
			}
			if tc.name == "untracked" {
				// The run has no KubeVoIP.
				for _, f := range []string{"kubevoip/objects.json", "kubevoip/node.log", "kubevoip/kube-proxy.log", "kube-proxy-worker-a.txt"} {
					delete(want, "../"+f)
				}
			}
			switch tc.fail {
			case "-- sh -c":
				delete(want, "kamailio/cfg-get.txt")
			case "get events -n kamailio":
				delete(want, "events.json")
			case "get -n kubevoip":
				delete(want, "../kubevoip/objects.json")
			case "logs -n kubevoip node":
				delete(want, "../kubevoip/node.log")
			case "logs -n kube-system":
				delete(want, "../kubevoip/kube-proxy.log")
			case "third get pods -A":
				delete(want, "logs/relay-voip-ns1-relay-1.log")
				delete(want, "logs/relay-voip-ns1-relay-4.log")
			case "logs -n voip-ns1 relay-1 -c relay":
				delete(want, "logs/relay-voip-ns1-relay-1.log")
			}
			if strings.HasPrefix(tc.kamailio.counts, "u1 1") {
				want["logs/kamailio-previous.log"] = "previous\n"
				want["controlterms.json"] = "terms\n"
			}
			if tc.kamailio.counts == "" {
				delete(want, "logs/kamailio-restarts.txt")
			}
			switch tc.sshFail {
			case "/metrics":
				delete(want, "../kube-proxy-worker-a.txt")
			case "ng.journal":
				delete(want, "journal-worker-a-"+uid+".ng.journal")
				delete(want, "journal-worker-a-"+empty+".ng.journal")
			case "cat /var/lib/dra-voip/state.db":
				delete(want, "state-worker-a.db")
				delete(want, "state-worker-a.db.sha256")
			}
			probes := []string{"probe 10.78.0.10 9500 2000 " + filepath.Join(g2, "clock", "probe-cp.txt"),
				"probe 10.78.0.13 9500 2000 " + filepath.Join(g2, "clock", "probe-worker-a.txt"),
				"probe 10.78.0.21 9500 2000 " + filepath.Join(g2, "clock", "probe-ua-1.txt"),
				"probe 10.78.0.22 9500 2000 " + filepath.Join(g2, "clock", "probe-ua-2.txt")}
			if noCP {
				delete(want, "clock/probe-cp.txt")
				probes = probes[1:]
			}
			for f, w := range want {
				got, err := os.ReadFile(filepath.Join(g2, f))
				if err != nil || !strings.HasPrefix(string(got), w) {
					t.Errorf("record/g2/%s is %q (%v), want %q", f, got, err, w)
				}
			}
			for _, f := range []string{"logs/kamailio-previous.log", "journal-worker-b-u2.ng.journal", "clock/probe-cp.txt", "clock/probe-worker-b.txt", "state-worker-b.db",
				"logs/relay-voip-ns1-relay-2.log", "logs/relay-voip-ns1-relay-3.log"} {
				if _, err := os.Stat(filepath.Join(g2, f)); want[f] == "" && err == nil {
					t.Errorf("record/g2/%s is there", f)
				}
			}
			c, _ := os.ReadFile(calls)
			if !strings.Contains(string(c), "dravoip@10.78.0.13 -- sudo cat /var/lib/dra-voip/journal/"+uid+"/ng.journal") {
				t.Errorf("g3.sh record did not read the claim's journal on worker-a's VM at 10.78.0.13:\n%s", c)
			}
			if strings.Contains(string(c), kept) || strings.Contains(string(c), "relay-4 -c relay") {
				t.Errorf("g3.sh record read the journal or the log that the driver kept:\n%s", c)
			}
			if strings.Contains(string(c), before) || !strings.Contains(string(c), moved) {
				t.Errorf("g3.sh record read the journal %s, or not %s:\n%s", before, moved, c)
			}
			if strings.Contains(string(c), ";id") || strings.Contains(string(c), "id;") {
				t.Errorf("g3.sh record read the journal of a claim UID with ;id:\n%s", c)
			}
			logs := []string{"get pods -n kamailio", "-c kamailio\n", "get pods -n kamailio"}
			if want["logs/kamailio-previous.log"] != "" {
				logs = slices.Insert(logs, 2, "-c kamailio --previous\n")
			}
			if !labfake.InOrder(string(c), logs) {
				t.Errorf("g3.sh record did not read Kamailio's restart count before and after %q:\n%s", logs[1:len(logs)-1], c)
			}
			for _, p := range probes {
				if !labfake.InOrder(string(c), []string{p, "sleep 10\n"}) {
					t.Errorf("g3.sh record did not run %q before sleep 10:\n%s", p, c)
				}
			}
			if n := strings.Count(string(c), "dravoip@10.78.0.12 "); n != 1 {
				t.Errorf("g3.sh record reached worker-b's VM %d times, want once (its settings):\n%s", n, c)
			}
			if i, j := strings.LastIndex(string(c), "kubectl "), strings.Index(string(c), "systemctl stop kubelet"); j < i {
				t.Errorf("g3.sh record stopped kubelet at byte %d, before its last kubectl call at %d:\n%s", j, i, c)
			}
		})
	}
}

func TestLabScriptUsage(t *testing.T) {
	script := filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh")
	for _, args := range [][]string{nil, {"install", "/s", "/o", "fault"}, {"install", "/s", "/o", "blocks=9"},
		{"install", "/s", "/o", "g2"}, {"install", "/s", "/o", "g2", "seed=0"}, {"install", "/s", "/o", "seed=7"}, {"install", "/s", "/o", "relays"},
		{"install", "/s", "/o", "blocks-on=worker-a"}, {"install", "/s", "/o", "kamailio-on=worker-a"}, {"install", "/s", "/o", "g2", "seed=7", "kamailio-on=cp"}, {"install", "/s", "/o", "media-ports=4"}, {"install", "/s", "/o", "g2", "seed=7", "blocks-on=worker-c"},
		{"install", "/s", "/o", "g2", "seed=7", "media-ports=6"}, {"install", "/s", "/o", "g2", "seed=7", "relays", "blocks-on=worker-a"},
		{"install", "/s", "/o", "g2", "seed=7", "media-ports=516"}, {"install", "/s", "/o", "hash-table-tout=300"}, {"install", "/s", "/o", "rollback"}, {"install", "/s", "/o", "baseline"}, {"install", "/s", "/o", "g2", "seed=7", "baseline", "faults"}, {"install", "/s", "/o", "codec-change"}, {"install", "/s", "/o", "handover"},
		{"install", "/s", "/o", "load-uas"}, {"install", "/s", "/o", "untracked"}, {"install", "/s", "/o", "g2", "seed=7", "untracked"},
		{"install", "/s", "/o", "declare-proxy"},
		{"install", "/s", "/o", "ten-uas"},
		{"install", "/s", "/o", "g2", "seed=7", "load-uas", "ten-uas"},
		{"install", "/s", "/o", "learning-delayed"}, {"install", "/s", "/o", "no-strict-source"}, {"install", "/s", "/o", "g2", "seed=7", "rollback", "learning-delayed"}, {"install", "/s", "/o", "g2", "seed=7", "baseline", "learning-delayed"},
		{"install", "/s", "/o", "base"}, {"install", "/s", "/o", "g2", "seed=7", "base", "base-node"}, {"install", "/s", "/o", "g2", "seed=7", "base", "rollback"}, {"install", "/s", "/o", "g2", "seed=7", "base", "baseline"}, {"install", "/s", "/o", "g2", "seed=7", "base", "learning-delayed"},
		{"install", "/s", "/o", "g2", "seed=7", "base-node", "faults"},
		{"install", "/s", "/o", "kubevoip"}, {"install", "/s", "/o", "g2", "seed=7", "baseline", "kubevoip"}, {"install", "/s", "/o", "g2", "seed=7", "kubevoip", "learning-delayed"}, {"install", "/s", "/o", "g2", "seed=7", "base-node", "kubevoip"}, {"install", "/s", "/o", "g2", "seed=7", "kubevoip=x"},
		{"install", "/s", "/o", "g2", "seed=7", "hash-table-tout=0"}, {"install", "/s", "/o", "g2", "seed=7", "hash-table-tout=3x"},
		{"record", "/s", "/o", "x"}, {"remove", "/s", "/o"},
		{"install", "/s"}, {"preflight", "/s", "/o"}} {
		err := exec.Command(script, args...).Run()
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 2 {
			t.Errorf("g3.sh %q: %v, want exit status 2", args, err)
		}
	}
}

// g3.sh preflight passes a stage that matches its SHA256SUMS on a host
// with QUIET, no remote gate job and THP defrag at defer, and refuses each of
// the others.
func TestLabScriptPreflight(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, home, stage string)
		ok   bool
	}{
		{"quiet", func(*testing.T, string, string) {}, true},
		{"no QUIET", func(t *testing.T, home, _ string) {
			if err := os.Remove(filepath.Join(home, "dra-voip-remote", "QUIET")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a changed stage", func(t *testing.T, _, stage string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(stage, "commit"): "d\n"})
		}, false},
		{"no process list", func(t *testing.T, home, _ string) {
			if err := os.WriteFile(filepath.Join(home, "pgrep"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", home+":"+os.Getenv("PATH"))
		}, false},
		{"a remote job", func(t *testing.T, home, _ string) { startJob(t, home, "tail", "-f", "/dev/null") }, false},
		// A job's shell that waits for QUIET to go does not count.
		{"a waiting job", func(t *testing.T, home, _ string) { startJob(t, home, "sleep", "60") }, true},
		{"defrag at madvise", func(t *testing.T, home, _ string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(home, "defrag"): "always defer defer+madvise [madvise] never\n"})
		}, false},
		{"defrag at never", func(t *testing.T, home, _ string) {
			labfake.WriteFiles(t, map[string]string{filepath.Join(home, "defrag"): "always defer defer+madvise madvise [never]\n"})
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, state, stage := t.TempDir(), t.TempDir(), t.TempDir()
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(home, "dra-voip-remote", "QUIET"): "",
				filepath.Join(home, "defrag"):                   "always [defer] defer+madvise madvise never\n",
				filepath.Join(state, "current"):                 "b1\n",
				filepath.Join(stage, "commit"):                  "c\n",
				filepath.Join(stage, "SHA256SUMS"):              fmt.Sprintf("%x  commit\n", sha256.Sum256([]byte("c\n"))),
			})
			tc.prep(t, home, stage)
			cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), "preflight", stage)
			// preflight must not need USER, which its environment may lack.
			env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "USER=") })
			cmd.Env = append(env, "HOME="+home, "LAB_STATE="+state, "THP_DEFRAG="+filepath.Join(home, "defrag"))
			if b, err := cmd.CombinedOutput(); (err == nil) != tc.ok {
				t.Errorf("g3.sh preflight: %v, want passing %v\n%s", err, tc.ok, b)
			}
		})
	}
}

// startJob runs name with args as a remote gate job of home until the
// test ends.
func startJob(t *testing.T, home, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = filepath.Join(home, "dra-voip-remote", "jobs", "j")
	if err := os.MkdirAll(cmd.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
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

// d12lab.sh revokes relay-x's claim before its first Prepare and, after the
// window, calls through relay-x.2 once its set is a candidate. Without a
// Ready relay-x.2, or while its set is no candidate, it places no call and
// says so in relay.exit.
func TestD12LabDriver(t *testing.T) {
	for _, tc := range [][2]string{{"True", "true"}, {"False", "true"}, {"True", "false"}} {
		ready, candidate := tc[0], tc[1]
		kubectl := `case "$*" in
*"pod relay-x -o jsonpath"*) echo claim-x ;;
*"pod relay-x -o json"*) echo '{"metadata": {"name": "relay-x", "uid": "p1"}, "spec": {"nodeName": "worker-a"}}' ;;
*"resourceclaim -o json claim-x"*) echo '{"metadata": {"name": "claim-x", "uid": "u1"}, "status": {"allocation": {}}}' ;;
*"get -n voip-ns1 pods -o json") echo '{"items": [{"metadata": {"name": "relay-x", "uid": "p1"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}},
  {"metadata": {"name": "relay-x.2", "uid": "p2"}, "status": {"conditions": [{"type": "Ready", "status": "` + ready + `"}], "resourceClaimStatuses": [{"resourceClaimName": "claim-2"}]}}]}' ;;
*"resourceclaim claim-2 -o jsonpath"*) echo u2 ;;
*"get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "u2", "candidate": ` + candidate + `, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"--watch"*) echo '{"type": "ADDED", "object": {}}'; exec sleep 30 ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*) echo '{}' ;;
esac
`
		env, calls := labfake.Lab(t, kubectl)
		state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-d12"}`,
			filepath.Join(stage, "bin", "g0run"):                 "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\n",
		})
		out := t.TempDir()
		cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "d12lab.sh"), out)
		cmd.Env = append(append(os.Environ(), env...), "D12_WINDOW=0", "D12_CANDIDATE=1")
		// A watch left running holds the output open past the driver's end.
		cmd.WaitDelay = 5 * time.Second
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("d12lab.sh: %v\n%s", err, b)
		}
		b, _ := os.ReadFile(calls)
		files := []string{"pod-before.json", "claim-before.json", "unprepare.json", "pods-watch.json", "window", "events-after.json", "claims-after.json", "relayepochs-after.json", "node-mark.txt", "node-after.log"}
		want := []string{"kubectl --kubeconfig", "cordon worker-b", "STOP", "create -f", "unprepare -namespace voip-ns1 -name claim-x -uid u1", "CONT", "uncordon worker-b"}
		if ready == "True" && candidate == "true" {
			files = append(files, "call.exit", "call-setauthorities.json")
			want = append(want, "logs -n dra-voip-system", "g0run lab variant -case M01 -purpose check -oracle ", " -out "+out+"/call ", "-duration 20s\n")
			_, file, _ := strings.Cut(string(b), " -oracle ")
			file, _, _ = strings.Cut(file, " ")
			if _, _, err := oracle.LoadApproved(file); err != nil {
				t.Errorf("d12lab.sh's oracle: %v", err)
			}
		} else {
			files = append(files, "relay-pods.json", "relay-claims.json", "relay-setauthorities.json", "relay.exit")
			if strings.Contains(string(b), "g0run") {
				t.Errorf("d12lab.sh with relay-x.2 Ready %s and candidate %s placed a call:\n%s", ready, candidate, b)
			}
		}
		if m, _ := os.ReadFile(filepath.Join(out, "marks.tsv")); !strings.HasPrefix(string(m), "window-end\t") {
			t.Errorf("marks.tsv is %q, want the window's end", m)
		}
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(out, f)); err != nil {
				t.Errorf("d12lab.sh with relay-x.2 Ready %s left no %s: %v", ready, f, err)
			}
		}
		if !labfake.InOrder(string(b), want) {
			t.Errorf("d12lab.sh's steps are not in the order %q:\n%s", want, b)
		}
	}
}

// The lab installs what a case needs: D03 holds relay-1 and runs the fault
// build of dra-voip-node; T01 runs on the G2 path with two blocks. Each
// names its blocks. M12 has both on worker-a, for a handover there.
func TestNewLabRun(t *testing.T) {
	for id, want := range map[string][]string{"D03": {"hold-relay", "faults", "blocks=1"}, "T01": {"g2", "blocks=2"}, "D12": {"g2", "blocks=1"},
		"M12": {"g2", "blocks-on=worker-a", "media-ports=4", "blocks=2"}} {
		i := slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == id })
		if got := newLabRun("/r", "/s", "/st", cases[i].OnLab()).install; !slices.Equal(got, want) {
			t.Errorf("%s installs with %q, want %q", id, got, want)
		}
	}
	if got := newLabRun("/r", "/s", "/st", g3.Case{Blocks: 2}).install; !slices.Equal(got, []string{"blocks=2"}) {
		t.Errorf("a case of 2 blocks installs with %q, want blocks=2", got)
	}
	if got, want := newLabRun("/r", "/s", "/st", g3.Case{G2: true, Relays: true, Faults: true, RelayFaults: true}).install,
		[]string{"g2", "relays", "faults", "relay-faults", "blocks=1"}; !slices.Equal(got, want) {
		t.Errorf("a case on the G2 path with its relays installs with %q, want %q", got, want)
	}
	// g3.sh decides which worker it takes; the run passes the row's.
	if got, want := newLabRun("/r", "/s", "/st", g3.Case{G2: true, Blocks: 2, BlocksOn: "worker-b", MediaPorts: 4}).install,
		[]string{"g2", "blocks-on=worker-b", "media-ports=4", "blocks=2"}; !slices.Equal(got, want) {
		t.Errorf("a case with its blocks on worker-b and 4 media ports installs with %q, want %q", got, want)
	}
}

// With g2, the case's or the variant's, the install takes the run's seed,
// and the run records that the seed draws the inventory too.
func TestLabSetupSeed(t *testing.T) {
	for _, tc := range []struct {
		c        g3.Case
		install  string
		controls []runjson.SeedControl
	}{
		{g3.Case{G2: true, Blocks: 2}, " g2 blocks=2 seed=7\n", []runjson.SeedControl{"test-order", "inventory"}},
		{g3.Case{Blocks: 2}, " blocks=2\n", []runjson.SeedControl{"test-order"}},
		{g3.Case{Blocks: 2, Variants: []g3.Variant{{Name: "one", Install: []string{"g2"}}}}, " blocks=2 g2 seed=7\n", []runjson.SeedControl{"test-order", "inventory"}},
		{g3.Case{Blocks: 2, Variants: []g3.Variant{{Name: "two", Install: []string{"g2"}}}}, " blocks=2\n", []runjson.SeedControl{"test-order"}},
	} {
		var out bytes.Buffer
		l := newLabRun("/r", "/st", "/stage", tc.c)
		l.dry = &out
		r := g1.VariantRun{Run: runjson.Run{Variant: "one", Seed: &runjson.Seed{Value: 7, Controls: []runjson.SeedControl{"test-order"}}}}
		if err := l.setup(t.Context(), &r, "/ev/T00/one"); err != nil {
			t.Fatal(err)
		}
		want := "hack/lab/g3.sh install /stage /ev/T00/one" + tc.install
		if !strings.Contains(out.String(), want) || !slices.Equal(r.Seed.Controls, tc.controls) {
			t.Errorf("setup of %+v printed\n%s\nwith controls %q, want %q and %q", tc.c, out.String(), r.Seed.Controls, want, tc.controls)
		}
	}
}

// A variant's install options go to its own runs only.
func TestLabSetupVariantInstall(t *testing.T) {
	c := g3.Case{G2: true, Blocks: 2, Variants: []g3.Variant{{Name: "long"}, {Name: "hold", Install: []string{"hash-table-tout=300"}}}}
	for v, install := range map[string]string{"long": " g2 blocks=2 seed=7\n", "hold": " g2 blocks=2 hash-table-tout=300 seed=7\n"} {
		var out bytes.Buffer
		l := newLabRun("/r", "/st", "/stage", c)
		l.dry = &out
		r := g1.VariantRun{Run: runjson.Run{Variant: runjson.Variant(v), Seed: &runjson.Seed{Value: 7}}}
		if err := l.setup(t.Context(), &r, "/ev/M06/"+v); err != nil {
			t.Fatal(err)
		}
		if want := "hack/lab/g3.sh install /stage /ev/M06/" + v + install; !strings.Contains(out.String(), want) {
			t.Errorf("setup of variant %s printed\n%s\nwant %q", v, out.String(), want)
		}
	}
}

// kamailioPods is a case of a fake kubectl: Kamailio's Pod, not restarted.
const kamailioPods = `*"get pods -n kamailio"*) echo '{"items": [{"metadata": {"uid": "u1"}, "status": {"containerStatuses": [{"name": "kamailio", "restartCount": 0, "containerID": "c1"}]}}]}' ;;
`

// g3.sh install gives the chart the digest of the stage's fault build of
// dra-voip-node with faults, of voip-relay with relay-faults, and each
// worker N blocks with blocks=N; with g2 it installs the G2 path of
// g2path.sh for the seed and records Kamailio's Pod, with blocks-on and
// media-ports only on worker-a and of that width, with kamailio-on Kamailio
// on worker-a from cp's image, with hash-table-tout the chart's value, with load-uas SIPp's UAs or with ten-uas ua-e to
// ua-j, with codec-change
// Kamailio's switch for codec changes, with handover the node's values
// for it, and with rollback RTPengine 26.3 or with learning-delayed the one
// with delayed learning, which no other install loads. With untracked it
// installs a copy of the stage's chart whose g2.cfg differs only in that it
// does not set track-state. With kubevoip it then installs MetalLB and
// KubeVoIP from the stage.
func TestLabInstall(t *testing.T) {
	const track = `"track-state " + $shv(ngf);`
	cfg, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "deployments", "helm", "dra-voip", "files", "g2.cfg"))
	if err != nil || strings.Count(string(cfg), track) != 1 {
		t.Fatalf("the chart's g2.cfg sets track-state %d times, want once: %v", strings.Count(string(cfg), track), err)
	}
	untracked := strings.Replace(string(cfg), track, "$shv(ngf);", 1)
	for _, tc := range []struct {
		opts    []string
		devices string // per worker
		want    []string
		absent  []string
	}{
		{[]string{"hold-relay", "faults"}, "{}", []string{"managedNamespaces={voip-ns1,voip-ns2}",
			"images.node=localhost/dra-voip/dra-voip-node@sha256:ff", "relay.image=localhost/dra-voip/voip-relay@sha256:rr", "relay.protocol=1", "relay.startDeadlineSeconds=0",
			"manifests -blocks 1 "}, []string{"witness.source=kamailio", "voip-relay-faults", "rtpengine-26.3"}},
		{[]string{"blocks=2"}, "{}, {}", []string{"images.node=localhost/dra-voip/dra-voip-node@sha256:aa", "relay.image=localhost/dra-voip/voip-relay@sha256:rr",
			"manifests -blocks 2 "}, nil},
		{[]string{"relay-faults"}, "{}", []string{"relay.image=localhost/dra-voip/voip-relay-faults@sha256:rf"}, nil},
		{[]string{"g2", "seed=7", "hold-relay", "faults"}, "{}", []string{"manifests -seed 7 -blocks 1 -node worker-a,worker-b -ip 10.77.0.11,10.77.0.12 -machine-uuid uuid-a,uuid-b ",
			"-sets", "witness.source=kamailio --set relay.protocol=2", "images.node=localhost/dra-voip/dra-voip-node@sha256:ff",
			"images.executor=localhost/dra-voip/voip-kamailio-executor@sha256:xx", "relay.image=localhost/dra-voip/voip-relay@sha256:rr",
			"relay.rtpengineImage=localhost/dra-voip/rtpengine@sha256:ee", "relay.startDeadlineSeconds=0"},
			[]string{"create -f -", "witness.source=none", "voip-relay-faults", "rtpengine-26.3", "kamailio.rollback", "kamailio.codecChange"}},
		{[]string{"g2", "seed=7", "hold-relay", "faults", "blocks=1", "blocks=2"}, "{}, {}", []string{"manifests -seed 7 -blocks 2 ", "-sets", "witness.source=kamailio --set relay.protocol=2",
			"images.node=localhost/dra-voip/dra-voip-node@sha256:ff", "relay.startDeadlineSeconds=0"}, []string{"-blocks 1 ", "witness.source=none"}},
		{[]string{"g2", "seed=7", "rollback"}, "{}", []string{
			"images-rollback/rtpengine-26.3.oci.tar dravoip@10.78.0.11:/tmp/", "images-rollback/rtpengine-26.3.oci.tar dravoip@10.78.0.12:/tmp/",
			"relay.rtpengineImage=localhost/dra-voip/rtpengine-26.3@sha256:e3", "--set kamailio.rollback=true"}, []string{"rtpengine@sha256:ee", "strictSource"}},
		{[]string{"g2", "seed=7", "rollback", "untracked"}, "{}", []string{"--set kamailio.rollback=true"}, nil},
		{[]string{"g2", "seed=7", "learning-delayed", "no-strict-source"}, "{}", []string{
			"images-delayed/rtpengine-delayed.oci.tar dravoip@10.78.0.11:/tmp/", "images-delayed/rtpengine-delayed.oci.tar dravoip@10.78.0.12:/tmp/",
			"relay.rtpengineImage=localhost/dra-voip/rtpengine-delayed@sha256:de", "--set kamailio.strictSource=false"}, []string{"rtpengine@sha256:ee", "kamailio.rollback"}},
		{[]string{"g2", "seed=7", "codec-change"}, "{}", []string{"--set relay.protocol=2", "--set kamailio.codecChange=true"}, []string{"kamailio.rollback", "node.handover"}},
		{[]string{"g2", "seed=7", "handover"}, "{}", []string{"--set relay.protocol=2", "--set node.handover=true --set node.metricsPort=0",
			"--set node.updateStrategy.maxSurge=1 --set node.updateStrategy.maxUnavailable=0"}, nil},
		{[]string{"g2", "seed=7", "relays", "baseline"}, "", []string{
			"images-baseline/dra-voip-node.oci.tar dravoip@10.78.0.10:/tmp/", "images-baseline/dra-voip-node.oci.tar dravoip@10.78.0.11:/tmp/",
			"manifests -seed 7 -blocks 1 -node worker-a,worker-b -ip 10.77.0.11,10.77.0.12 -machine-uuid uuid-a,uuid-b -baseline\n", "-baseline -sets",
			"images.node=localhost/dra-voip/dra-voip-node@sha256:ba", "images.controller=localhost/dra-voip/voip-controller@sha256:bc",
			"relay.image=localhost/dra-voip/voip-relay@sha256:be", "--set baseline=true", "create -f -", "create -f -", "get endpointownerships"},
			[]string{"resourceslices", "resourceclaim", "kamailio.rollback"}},
		{[]string{"g2", "seed=7", "base"}, "{}", []string{
			"images-base/base-dra-voip-node.oci.tar dravoip@10.78.0.10:/tmp/", "images-base/base-dra-voip-node.oci.tar dravoip@10.78.0.11:/tmp/",
			"/chart-base --kubeconfig", "images.node=localhost/dra-voip/dra-voip-node@sha256:b0", "images.controller=localhost/dra-voip/voip-controller@sha256:b1",
			"images.executor=localhost/dra-voip/voip-kamailio-executor@sha256:bx", "relay.image=localhost/dra-voip/voip-relay@sha256:br"}, nil},
		{[]string{"g2", "seed=7", "base-node"}, "{}", []string{"images-base/base-dra-voip-node.oci.tar dravoip@10.78.0.11:/tmp/",
			"/chart --kubeconfig", "images.node=localhost/dra-voip/dra-voip-node@sha256:b0", "images.controller=localhost/dra-voip/voip-controller@sha256:cc",
			"relay.image=localhost/dra-voip/voip-relay@sha256:rr"}, nil},
		{[]string{"g2", "seed=7", "kubevoip"}, "{}", []string{"images-kubevoip/kubevoip-kubevoip.oci.tar dravoip@10.78.0.10:/tmp/", "helm install dra-voip ",
			"/kubevoip/metallb.yaml", "rollout status daemonset/speaker", "/kubevoip/l2.yaml", "helm install kubevoip ", "/kubevoip-0.6.8.tgz ",
			"image.repository=localhost/dra-voip/kubevoip-kubevoip,image.tag=v0.6.8 ", "rtpengineImage.repository=localhost/dra-voip/kubevoip-kubevoip-rtpengine,rtpengineImage.tag=v0.5.0",
			"/kubevoip/relay.yaml", "mediarelay/relay", "/kubevoip/gateway.yaml", "wait -n kubevoip --for=condition=Ready sipgateways,"}, []string{"create -f -"}},
		{[]string{"g2", "seed=7", "kubevoip=hostnetwork"}, "{}", []string{"helm install kubevoip ", "taint node worker-b dravoip.test/kubevoip:NoSchedule\n", "/kubevoip/relay.yaml",
			"mediarelay/relay", "taint node worker-b dravoip.test/kubevoip:NoSchedule-\n", "/kubevoip/gateway.yaml"}, []string{"create -f -"}},
		{[]string{"g2", "seed=7", "relays", "blocks=2"}, "{}, {}", []string{"manifests -seed 7 -blocks 2 ", "-sets",
			"images.node=localhost/dra-voip/dra-voip-node@sha256:aa", "relay.image=localhost/dra-voip/voip-relay@sha256:rr", "create -f -", "create -f -", "get endpointownerships"}, []string{"witness.source=none"}},
		// A variant's blocks replace the case's.
		{[]string{"g2", "seed=7", "blocks=2", "blocks=3"}, "{}, {}, {}", []string{"manifests -seed 7 -blocks 3 "}, []string{"-blocks 2 "}},
		{[]string{"g2", "seed=7", "blocks=2", "blocks-on=worker-a", "media-ports=4"}, "{}, {}",
			[]string{"manifests -seed 7 -blocks 2 -node worker-a -ip 10.77.0.11 -machine-uuid uuid-a -media-ports 4\n", "-media-ports 4 -sets",
				"nftrules -node worker-a"}, []string{"nftrules -node worker-b"}},
		{[]string{"g2", "seed=7", "kamailio-on=worker-a"}, "{}", []string{"ssh sudo ctr -n k8s.io images export --platform linux/amd64 - ghcr.io/kamailio/kamailio-ci@sha256:ka\n",
			"--set kamailio.listen=10.77.0.10:5060", "--set kamailio.listen=10.77.0.11:5060",
			`--set-json kamailio.nodeSelector={"node-role.kubernetes.io/control-plane": null, "kubernetes.io/hostname": "worker-a"}`, "nftrules -node worker-b"}, nil},
		{[]string{"g2", "seed=7", "hash-table-tout=300"}, "{}", []string{"path lab-ualist\n", "--set relay.protocol=2", "--set kamailio.hashTableTout=300"}, []string{"images export", "kamailio.nodeSelector"}},
		{[]string{"g2", "seed=7", "load-uas"}, "{}", []string{"path lab-ualist -load\n", "--set-file kamailio.uaList="}, []string{"intermediaries"}},
		{[]string{"g2", "seed=7", "declare-proxy"}, "{}", []string{"path lab-ualist\n", "--set kamailio.intermediaries=true"}, nil},
		{[]string{"g2", "seed=7", "ten-uas"}, "{}", []string{"path lab-ualist -ten\n", "--set-file kamailio.uaList="}, nil},
		{[]string{"g2", "seed=7", "relay-faults"}, "{}", []string{"images.node=localhost/dra-voip/dra-voip-node@sha256:aa",
			"relay.image=localhost/dra-voip/voip-relay-faults@sha256:rf"}, nil},
		// NG15's late, race and past-drain.
		{[]string{"g2", "seed=7", "blocks=2", "rollback", "relay-faults"}, "{}, {}", []string{
			"images-rollback/rtpengine-26.3.oci.tar dravoip@10.78.0.11:/tmp/", "images-rollback/rtpengine-26.3.oci.tar dravoip@10.78.0.12:/tmp/",
			"relay.image=localhost/dra-voip/voip-relay-faults@sha256:rf", "relay.rtpengineImage=localhost/dra-voip/rtpengine-26.3@sha256:e3",
			"--set kamailio.rollback=true"}, nil},
	} {
		ssh := `case "$*" in
*"images ls"*) printf 'localhost/dra-voip/dra-voip-node:dev sha256:aa\nlocalhost/dra-voip/dra-voip-node:faults sha256:ff\n'
  printf 'localhost/dra-voip/voip-controller:dev sha256:cc\nlocalhost/dra-voip/voip-relay:dev sha256:rr\n'
  printf 'localhost/dra-voip/voip-relay-faults:abc sha256:rf\n'
  printf 'localhost/dra-voip/dra-voip-node:baseline sha256:ba\nlocalhost/dra-voip/voip-controller:baseline sha256:bc\n'
  printf 'localhost/dra-voip/voip-relay:baseline sha256:be\n'
  printf 'localhost/dra-voip/voip-kamailio-executor:dev sha256:xx\nlocalhost/dra-voip/postgres:dev sha256:pp\n'
  printf 'localhost/dra-voip/rtpengine:mr26.0.1.33 sha256:ee\nlocalhost/dra-voip/rtpengine-26.3:mr26.3.1.8 sha256:e3\n'
  printf 'localhost/dra-voip/rtpengine-delayed:mr26.0.1.33 sha256:de\n'
  printf 'localhost/dra-voip/dra-voip-node:base sha256:b0\nlocalhost/dra-voip/voip-controller:base sha256:b1\n'
  printf 'localhost/dra-voip/voip-relay:base sha256:br\nlocalhost/dra-voip/voip-kamailio-executor:base sha256:bx\n' ;;
esac
`
		// With blocks-on, worker-b publishes no device.
		devicesB := tc.devices
		if slices.Contains(tc.opts, "blocks-on=worker-a") {
			devicesB = ""
		}
		kubectl := `case "$*" in
*resourceslices*) echo '{"items": [{"spec": {"driver": "dra.voip", "nodeName": "worker-a", "devices": [` + tc.devices + `]}},
  {"spec": {"driver": "dra.voip", "nodeName": "worker-b", "devices": [` + devicesB + `]}}]}' ;;
*"node worker-a -o jsonpath={.status.nodeInfo.systemUUID}"*) echo uuid-a ;;
*"node worker-b -o jsonpath={.status.nodeInfo.systemUUID}"*) echo uuid-b ;;
*"get controlterm kamailio-0"*) echo '{"spec": {"term": 1}, "status": {"fenceAck": {"term": 1}, "admission": "Open"}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*annotations.dra*voip/grant*) echo u1 ;;
*"create -f -"*) cat >/dev/null ;;
` + kamailioPods + `*"cat /cfg/g2.cfg") echo "a g2.cfg" ;;
*) echo '{}' ;;
esac
`
		env, calls := labfake.Lab(t, kubectl)
		stage := strings.TrimPrefix(env[2], "STAGE=")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(stage, "images.env"): "NODE=localhost/dra-voip/dra-voip-node:dev\nNODE_FAULTS=localhost/dra-voip/dra-voip-node:faults\n" +
				"CONTROLLER=localhost/dra-voip/voip-controller:dev\nRELAY=localhost/dra-voip/voip-relay:dev\n" +
				"RELAY_FAULTS=localhost/dra-voip/voip-relay-faults:abc\n" +
				"EXECUTOR=localhost/dra-voip/voip-kamailio-executor:dev\nPOSTGRES=localhost/dra-voip/postgres:dev\n" +
				"RTPENGINE_ROLLBACK=localhost/dra-voip/rtpengine-26.3:mr26.3.1.8\nRTPENGINE_DELAYED=localhost/dra-voip/rtpengine-delayed:mr26.0.1.33\n" +
				"NODE_BASELINE=localhost/dra-voip/dra-voip-node:baseline\nCONTROLLER_BASELINE=localhost/dra-voip/voip-controller:baseline\n" +
				"RELAY_BASELINE=localhost/dra-voip/voip-relay:baseline\n",
			filepath.Join(stage, "images-baseline", "dra-voip-node.oci.tar"):    "tar",
			filepath.Join(stage, "images-delayed", "rtpengine-delayed.oci.tar"): "tar",
			filepath.Join(stage, "images-rollback", "rtpengine-26.3.oci.tar"):   "tar",
			filepath.Join(stage, "chart", "files", "g2.cfg"):                    string(cfg),
			filepath.Join(stage, "chart", "values.yaml"):                        "images:\n  kamailio: ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:ka\n",
			filepath.Join(stage, "commit"):                                      "abc\n",
			filepath.Join(stage, "bin", "manifests"):                            "#!/bin/sh\necho \"manifests $*\" >>" + calls + "\necho manifests\n",
			filepath.Join(stage, "bin", "nftrules"):                             "#!/bin/sh\necho \"nftrules $*\" >>" + calls + "\necho batch\n",
			filepath.Join(stage, "bin", "path"):                                 "#!/bin/sh\necho \"path $*\" >>" + calls + "\necho \"1 10.77.0.21 32 5060\"\necho \"1 10.77.0.22 32 5060\"\n",
			filepath.Join(stage, "images-base.env"): "NODE=localhost/dra-voip/dra-voip-node:base\nCONTROLLER=localhost/dra-voip/voip-controller:base\n" +
				"RELAY=localhost/dra-voip/voip-relay:base\nEXECUTOR=localhost/dra-voip/voip-kamailio-executor:base\nPOSTGRES=localhost/dra-voip/postgres:dev\n",
			filepath.Join(stage, "images-base", "base-dra-voip-node.oci.tar"):    "tar",
			filepath.Join(stage, "chart-base", "files", "g2.cfg"):                "a base g2.cfg\n",
			filepath.Join(stage, "commit-base"):                                  "def\n",
			filepath.Join(stage, "images-kubevoip", "kubevoip-kubevoip.oci.tar"): "tar",
			filepath.Join(stage, "kubevoip", "metallb-native.yaml"):              "        image: quay.io/metallb/speaker:v0.16.2\n",
		})
		bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(bin, "ssh"):  "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + "\ncat >/dev/null\n" + ssh,
			filepath.Join(bin, "scp"):  "#!/bin/sh\necho \"scp $*\" >>" + calls + "\n",
			filepath.Join(bin, "helm"): "#!/bin/sh\necho \"helm $*\" >>" + calls + "\n",
		})
		out := t.TempDir()
		cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), append([]string{"install", stage, out}, tc.opts...)...)
		cmd.Env = append(os.Environ(), env...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("g3.sh install %q: %v\n%s", tc.opts, err, b)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "install.txt")); string(b) != strings.Join(tc.opts, " ")+"\n" {
			t.Errorf("g3.sh install %q wrote install.txt %q", tc.opts, b)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "record", "g2-start", "logs", "kamailio-restarts.txt")); tc.opts[0] == "g2" && string(b) != "u1 0 c1 -\n" {
			t.Errorf("g3.sh install %q wrote %q of Kamailio's Pod", tc.opts, b)
		}
		tag := ""
		if slices.Contains(tc.opts, "declare-proxy") {
			tag = " proxy"
		}
		if b, _ := os.ReadFile(filepath.Join(out, "ua.list")); tc.opts[0] == "g2" && string(b) != "1 10.77.0.21 32 5060"+tag+"\n1 10.77.0.22 32 5060\n" {
			t.Errorf("g3.sh install %q wrote ua.list %q", tc.opts, b)
		}
		b, _ := os.ReadFile(calls)
		if !labfake.InOrder(string(b), tc.want) {
			t.Errorf("g3.sh install %q did not pass %q in order:\n%s", tc.opts, tc.want, b)
		}
		for _, a := range tc.absent {
			if strings.Contains(string(b), a) {
				t.Errorf("g3.sh install %q ran %q:\n%s", tc.opts, a, b)
			}
		}
		// The G2 path's judge compares this file with the stage's g2.cfg.
		if slices.Contains(tc.opts, "g2") {
			if b, err := os.ReadFile(filepath.Join(out, "record", "g2-start", "kamailio", "g2.cfg")); string(b) != "a g2.cfg\n" {
				t.Errorf("g3.sh install %q wrote g2.cfg %q at the start, %v", tc.opts, b, err)
			}
			want := ""
			if slices.Contains(tc.opts, "base") {
				want = fmt.Sprintf("%x\n", sha256.Sum256([]byte("a base g2.cfg")))
			}
			if slices.Contains(tc.opts, "untracked") {
				want = fmt.Sprintf("%x\n", sha256.Sum256([]byte(strings.TrimRight(untracked, "\n"))))
			}
			if b, _ := os.ReadFile(filepath.Join(out, "record", "g2-start", "stage-g2.cfg.sha256")); string(b) != want {
				t.Errorf("g3.sh install %q wrote the hash %q of its chart's g2.cfg, want %q", tc.opts, b, want)
			}
		}
		chart := filepath.Join(stage, "chart")
		if slices.Contains(tc.opts, "base") {
			chart += "-base"
		}
		if slices.Contains(tc.opts, "untracked") {
			chart = filepath.Join(out, "chart")
			if b, err := os.ReadFile(filepath.Join(chart, "files", "g2.cfg")); string(b) != untracked {
				t.Errorf("g3.sh install %q: %v; want the stage's g2.cfg without track-state, and no other change", tc.opts, err)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(stage, "chart", "files", "g2.cfg")); string(b) != string(cfg) {
			t.Errorf("g3.sh install %q changed the stage's g2.cfg", tc.opts)
		}
		if want := "helm install dra-voip " + chart + " "; !strings.Contains(string(b), want) {
			t.Errorf("g3.sh install %q did not run %q:\n%s", tc.opts, want, b)
		}
		charts := 1
		if i := slices.IndexFunc(tc.opts, func(o string) bool { return strings.HasPrefix(o, "kubevoip") }); i >= 0 {
			charts = 2
			end := "end: 22511\n"
			if tc.opts[i] == "kubevoip=hostnetwork" {
				end = "end: 22255\n  network:\n    mode: HostNetwork\n    service:\n      type: ClusterIP\n    replicaOverrides:\n    - replica: 0\n      externalAddress: 10.78.0.11\n"
			}
			if b, _ := os.ReadFile(filepath.Join(out, "kubevoip", "relay.yaml")); !strings.Contains(string(b), end) {
				t.Errorf("g3.sh install %q wrote relay.yaml %q without %q", tc.opts, b, end)
			}
			for f, want := range map[string]string{"metallb.yaml": "image: localhost/dra-voip/metallb-speaker:v0.16.2\n", "l2.yaml": "- 10.77.0.240-10.77.0.247\n",
				"relay.yaml": "image: localhost/dra-voip/kubevoip-kubevoip-rtpengine:v0.5.0\n"} {
				if b, err := os.ReadFile(filepath.Join(out, "kubevoip", f)); !strings.Contains(string(b), want) {
					t.Errorf("g3.sh install %q wrote %s %q, %v, without %q", tc.opts, f, b, err, want)
				}
			}
		}
		if n := strings.Count(string(b), "helm install"); n != charts {
			t.Errorf("g3.sh install %q ran helm install %d times, want %d", tc.opts, n, charts)
		}
	}
}

// g3.sh install stops before it touches the lab when the stage's
// images.env does not name the image that an option wants, or the stage
// has none of KubeVoIP's.
func TestLabInstallNoImage(t *testing.T) {
	for opt, want := range map[string]string{"relay-faults": "RELAY_FAULTS", "rollback": "RTPENGINE_ROLLBACK", "baseline": "NODE_BASELINE", "learning-delayed": "RTPENGINE_DELAYED", "kubevoip": "images-kubevoip"} {
		env, calls := labfake.Lab(t, "")
		stage := strings.TrimPrefix(env[2], "STAGE=")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(stage, "images.env"): "NODE=localhost/dra-voip/dra-voip-node:dev\nRELAY=localhost/dra-voip/voip-relay:dev\n" + strings.ReplaceAll(want, "-", "_") + "=\n",
			filepath.Join(stage, "commit"):     "abc\n",
		})
		cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), "install", stage, t.TempDir(), "g2", "seed=7", opt)
		cmd.Env = append(os.Environ(), env...)
		b, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(b), "no "+want) {
			t.Errorf("g3.sh install %s without %s: %v, want it to stop for want of it:\n%s", opt, want, err, b)
		}
		if c, _ := os.ReadFile(calls); len(c) != 0 {
			t.Errorf("g3.sh install %s without %s ran:\n%s", opt, want, c)
		}
	}
}

// g3.sh install with untracked stops before it touches the lab when the
// stage's g2.cfg does not set track-state.
func TestLabInstallUntrackedStops(t *testing.T) {
	env, calls := labfake.Lab(t, "")
	stage := strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(stage, "images.env"):               "NODE=n\nRELAY=r\nRTPENGINE_ROLLBACK=e\n",
		filepath.Join(stage, "chart", "files", "g2.cfg"): "$var(ofl) = $shv(ngf);\n",
	})
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "g3.sh"), "install", stage, t.TempDir(), "g2", "seed=7", "rollback", "untracked")
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(b), "does not set track-state once") {
		t.Errorf("g3.sh install: %v, want it to stop:\n%s", err, b)
	}
	if c, _ := os.ReadFile(calls); len(c) != 0 {
		t.Errorf("g3.sh install ran:\n%s", c)
	}
}

// labController runs g3.sh install with opts and the pinned helm rendering
// the chart and returns the voip-controller Deployment it rendered. Its
// image's digest is cp's: sha256 of 64 c.
func labController(t *testing.T, opts ...string) appsv1.Deployment {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..", "..")
	helm := helmtest.Bin(t, filepath.Join(root, "_output", "helm"), helmtest.Version)
	chart, err := filepath.Abs(filepath.Join(root, "deployments", "helm", "dra-voip"))
	if err != nil {
		t.Fatal(err)
	}
	env, _ := labfake.Lab(t, `case "$*" in
*resourceslices*) echo '{"items": [{"spec": {"driver": "dra.voip", "nodeName": "worker-a", "devices": [{}]}},
  {"spec": {"driver": "dra.voip", "nodeName": "worker-b", "devices": [{}]}}]}' ;;
*"get controlterm kamailio-0"*) echo '{"spec": {"term": 1}, "status": {"fenceAck": {"term": 1}, "admission": "Open"}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
`+kamailioPods+`*) echo '{}' ;;
esac
`)
	stage := strings.TrimPrefix(env[2], "STAGE=")
	if err := os.Symlink(chart, filepath.Join(stage, "chart")); err != nil {
		t.Fatal(err)
	}
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(stage, "images.env"): "NODE=localhost/dra-voip/dra-voip-node:dev\nCONTROLLER=localhost/dra-voip/voip-controller:dev\n" +
			"RELAY=localhost/dra-voip/voip-relay:dev\nEXECUTOR=localhost/dra-voip/voip-kamailio-executor:dev\nPOSTGRES=localhost/dra-voip/postgres:dev\n",
		filepath.Join(stage, "commit"):           "abc\n",
		filepath.Join(stage, "bin", "manifests"): "#!/bin/sh\necho manifests\n",
		filepath.Join(stage, "bin", "nftrules"):  "#!/bin/sh\necho batch\n",
		filepath.Join(stage, "bin", "path"):      "#!/bin/sh\necho \"1 10.77.0.21 32 5060\"\n",
		filepath.Join(bin, "ssh"): `#!/bin/sh
c=` + digest("b") + `
case "$*" in *dravoip@10.78.0.10*) c=` + digest("c") + ` ;; esac
case "$*" in *"images ls"*) printf '%s %s\n' localhost/dra-voip/dra-voip-node:dev ` + digest("a") + ` localhost/dra-voip/voip-controller:dev "$c" \
  localhost/dra-voip/voip-relay:dev ` + digest("d") + ` localhost/dra-voip/rtpengine:mr26.0.1.33 ` + digest("e") + ` \
  localhost/dra-voip/voip-kamailio-executor:dev ` + digest("f") + ` localhost/dra-voip/postgres:dev ` + digest("f") + ` ;; esac
cat >/dev/null
`,
		filepath.Join(bin, "helm"): "#!/bin/sh\nshift\nexec " + helm + " template \"$@\" --kube-version v1.38.0\n",
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join(root, "hack", "lab", "g3.sh"), append([]string{"install", stage, out}, opts...)...)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("g3.sh install %q: %v\n%s", opts, err, b)
	}
	rendered, err := os.ReadFile(filepath.Join(out, "helm.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	for doc := range strings.SplitSeq(string(rendered), "\n---\n") {
		var m struct {
			Kind     string
			Metadata struct{ Name string }
		}
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("%v in\n%s", err, doc)
		}
		if m.Kind == "Deployment" && m.Metadata.Name == "voip-controller" {
			if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
				t.Fatal(err)
			}
		}
	}
	if d.Name == "" {
		t.Fatalf("helm rendered no Deployment voip-controller:\n%s", rendered)
	}
	return d
}

// g3.sh install puts voip-controller on cp, by the digest cp imported, also
// on the G2 path. The test fails if the chart ignores the placement values.
func TestLabInstallControllerOnCP(t *testing.T) {
	cp := "node-role.kubernetes.io/control-plane"
	tol := []corev1.Toleration{{Key: cp, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	for _, opts := range [][]string{nil, {"g2", "seed=7"}} {
		p := labController(t, opts...).Spec.Template.Spec
		if !maps.Equal(p.NodeSelector, map[string]string{cp: ""}) || !slices.Equal(p.Tolerations, tol) {
			t.Errorf("install %q: voip-controller's nodeSelector %v, tolerations %+v, want %s and its NoSchedule toleration", opts, p.NodeSelector, p.Tolerations, cp)
		}
		if want := "localhost/dra-voip/voip-controller@sha256:" + strings.Repeat("c", 64); len(p.Containers) != 1 || p.Containers[0].Image != want {
			t.Errorf("install %q: voip-controller's containers %+v, want one of image %s", opts, p.Containers, want)
		}
	}
}

// F02's relay step takes voip-controller off worker-a, the worker it cuts.
// The patch is applied as the API server applies a merge patch, and the
// result must select a lab node.
func TestF02ControllerOnLabNode(t *testing.T) {
	nodes := map[string]labels.Set{
		"cp":       {corev1.LabelHostname: "cp", "node-role.kubernetes.io/control-plane": ""},
		"worker-a": {corev1.LabelHostname: "worker-a"},
		"worker-b": {corev1.LabelHostname: "worker-b"},
	}
	installed := labController(t)
	unplaced := *installed.DeepCopy()
	unplaced.Spec.Template.Spec.NodeSelector = nil
	for _, tt := range []struct {
		name string
		d    appsv1.Deployment
		want []string
	}{
		{"g3.sh install", installed, []string{"cp"}},
		{"no placement", unplaced, []string{"worker-b"}},
	} {
		dir := t.TempDir()
		b, err := json.Marshal(tt.d)
		if err != nil {
			t.Fatal(err)
		}
		patch := filepath.Join(dir, "patch")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(dir, "deployment.json"): string(b),
			filepath.Join(dir, "bin", "kubectl"): `#!/bin/sh
case "$*" in
*"deployment voip-controller -o json") cat ` + filepath.Join(dir, "deployment.json") + ` ;;
patch*) shift $(($# - 1)); printf %s "$1" >` + patch + ` ;;
esac
`,
		})
		// The relays come after the move, and the test stops there.
		cmd := exec.Command("bash", "-c", `set -o errexit -o nounset -o pipefail
kubectl=(kubectl) ns=voip-ns1 worker=worker-a worker2=worker-b
step() { :; }
add_relay() { exit 0; }
. test/e2e/g3/f02lib.sh
f02_relays`)
		cmd.Dir = filepath.Join("..", "..", "..", "..", "..")
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: f02_relays: %v\n%s", tt.name, err, b)
		}
		d := tt.d
		if p, err := os.ReadFile(patch); err == nil {
			got, err := fake.NewClientset(&d).AppsV1().Deployments(d.Namespace).Patch(t.Context(), d.Name, types.MergePatchType, p, metav1.PatchOptions{})
			if err != nil {
				t.Fatalf("%s: patch %s: %v", tt.name, p, err)
			}
			d = *got
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		sel := labels.SelectorFromSet(d.Spec.Template.Spec.NodeSelector)
		var got []string
		for _, n := range slices.Sorted(maps.Keys(nodes)) {
			if sel.Matches(nodes[n]) {
				got = append(got, n)
			}
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: after f02_relays voip-controller's nodeSelector %v selects lab nodes %q, want %q", tt.name, d.Spec.Template.Spec.NodeSelector, got, tt.want)
		}
	}
}

// g2_relay with no node creates a Relay of any node, and with nowait
// waits for its Pod only, as for a relay that is to stay Pending.
func TestG2Relay(t *testing.T) {
	kubectl := `case "$*" in
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"create -f -"*) jq -c . >>"$LAB_STATE/calls" ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	lib := filepath.Join("..", "..", "..", "..", "..", "hack", "lab", "lib.sh")
	cmd := exec.Command("bash", "-c", `set -eu; out=$1 stage=$STAGE; . "$2"; g2_relay voip-ns2 relay-c "" nowait; g2_relay voip-ns1 relay-a worker-a`,
		"bash", t.TempDir(), lib)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("g2_relay: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(calls)
	want := []string{`"metadata":{"name":"relay-c","namespace":"voip-ns2"},"spec":{}}`, "get -n voip-ns2 pod relay-c",
		`"metadata":{"name":"relay-a","namespace":"voip-ns1"},"spec":{"nodeNames":["worker-a"]}}`, "wait -n voip-ns1 --for=condition=Ready pod/relay-a"}
	if !labfake.InOrder(string(b), want) || strings.Contains(string(b), "pod/relay-c") {
		t.Errorf("g2_relay's steps are not %q in order, with no wait for relay-c to be Ready:\n%s", want, b)
	}
}

// x03lab.sh places relay-1's call, lists relay-2 and a Pending relay-3
// once both sides' media reach relay-1, restarts voip-controller by the
// variant and waits for it to be Ready, and leaves what the X03 judge
// reads. The fake's media show on the second read, relay-3's claim as the
// reason it is Pending on the second, and the new voip-controller Ready
// on the third.
func TestX03LabDriver(t *testing.T) {
	t.Parallel()
	kubectl := `count() { echo >>"$LAB_STATE/$1"; wc -l <"$LAB_STATE/$1"; }
case "$*" in
*"-l app.kubernetes.io/name=voip-controller -o json"*)
  uid=c1 n=0 ready=True
  [ ! -e "$LAB_STATE/deleted" ] || uid=c2
  [ ! -e "$LAB_STATE/killed" ] || n=1
  if [ -e "$LAB_STATE/deleted" ] || [ -e "$LAB_STATE/killed" ]; then [ "$(count reads)" -gt 2 ] && [ ! -e "$LAB_STATE/unready" ] || ready=False; fi
  echo '{"items": [{"metadata": {"uid": "'$uid'"}, "spec": {"nodeName": "worker-b", "containers": [{"image": "voip-controller:t"}]}, "status": {"containerStatuses": [{"restartCount": '$n'}],
    "conditions": [{"type": "Ready", "status": "'$ready'"}]}}]}' ;;
*"delete pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller"*) touch "$LAB_STATE/deleted" ;;
*"logs -n voip-ns1 relay-1 -c relay"*) printf 'Confirmed peer address\n%.0s' $(seq "$(($(count media) > 1 ? 4 : 3))") ;;
*"get node worker-b -o"*) echo 10.78.0.12 ;;
*"get nodes -o jsonpath"*) echo worker-b ;;
*"get nodes --watch"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "worker-b", "uid": "b", "resourceVersion": "7"}}}'; exec sleep 60 ;;
*"get nodes -o json --request-timeout=10s") echo '{"items": [{"metadata": {"uid": "b", "resourceVersion": "7"}}]}' ;;
*"pod relay-3 -o json"*)
  why="2 cannot allocate all claims"
  [ "$(count pending)" -gt 1 ] || why="3 Insufficient cpu"
  echo '{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
  "message": "0/3 nodes are available: '"$why"'."}]}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"create -f -"*) jq -c . >>"$LAB_STATE/calls" ;;
*"kamcmd rtpengine.show all"*) echo "set 1001 relay-1" ;;
*"kamcmd htable.dump cand"*) echo "cand relay-1" ;;
*"-c executor"*) echo "executor log" ;;
*) echo '{}' ;;
esac
`
	for _, tc := range []struct {
		variant, fail string // fail: the ssh or kubectl command that fails, or "Ready", which voip-controller is never again
		after         bool   // it fails only from the restart on
		rc            int
		lost          string // the file that is then missing
		steps         string // the steps that steps.txt says failed
	}{
		{"sigterm", "", false, 0, "", ""},
		{"sigkill", "", false, 0, "", ""},
		{"sigterm", "get controlterms", false, 1, "", ""},
		// The call's end reads the ControlTerms too, but not the Leases.
		{"sigterm", "get controlterms", true, 1, "controlterms-after.json", "a read of the API around the call, a read of the cluster"},
		{"sigterm", "get leases", true, 1, "leases-after.json", "a read of the cluster"},
		{"sigterm", "--tail=-1", true, 1, "controller-after.log", "the read of voip-controller's log"},
		{"sigterm", "Ready", true, 0, "", ""},
		{"sigkill", "pkill", true, 1, "", "the command that restarts voip-controller"}, // ssh fails once it killed the process
		{"sigstop", "", false, 2, "", ""},
	} {
		name, when, ready := fmt.Sprintf("%s %s %t", tc.variant, tc.fail, tc.after), "true", "120"
		if tc.after {
			when = `[ -e "$LAB_STATE/deleted" ]`
		}
		env, calls := labfake.Lab(t, "case \"$*\" in *\""+cmp.Or(tc.fail, "never")+"\"*) "+when+" && exit 1 ;; esac\n"+kubectl)
		state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
		bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
		out := filepath.Join(t.TempDir(), tc.variant)
		pid := filepath.Join(state, "g0run.pid")
		// The call outlasts the restart, so the driver must wait for it. The
		// third read finds the new voip-controller Ready.
		call := callUntil(`[ "$(wc -l <"$LAB_STATE/reads")" -gt 2 ]`) + "sleep 2\necho g0run done >>" + calls + "\n"
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-x03"}`,
			filepath.Join(stage, "bin", "g0run"):                 "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\necho $$ >" + pid + "\n" + call,
			filepath.Join(out, "x"):                              "",
			filepath.Join(bin, "ssh"): "#!/bin/bash\nfor a; do case $a in dravoip@*) h=${a#dravoip@} ;; esac; done\n" +
				"echo \"ssh $h ${@: -1}\" >>" + calls + "\ncat >/dev/null\n" +
				"case \"${@: -1}\" in *pkill*) touch " + state + "/killed ;; esac\n" +
				"case \"${@: -1}\" in *" + cmp.Or(tc.fail, "never") + "*) exit 1 ;; esac\n",
		})
		if tc.fail == "Ready" {
			ready = "5"
			labfake.WriteFiles(t, map[string]string{filepath.Join(state, "unready"): ""})
		}
		// A file, not a pipe: an orphan left holding the driver's output
		// would keep CombinedOutput waiting until it ends.
		log, err := os.Create(filepath.Join(state, "driver.log"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "x03lab.sh"), out)
		cmd.Env = append(os.Environ(), append(env, "X03_VARIANT="+tc.variant, "X03_SETTLE=0", "X03_READY="+ready, labfake.FastSleep(t))...)
		cmd.Stdout, cmd.Stderr = log, log
		err = errors.Join(cmd.Run(), log.Close())
		if rc := cmd.ProcessState.ExitCode(); rc != tc.rc {
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("%s: x03lab.sh exit %d, want %d: %v\n%s", name, rc, tc.rc, err, b)
		}
		if p, err := os.ReadFile(pid); err == nil {
			// A signal to PID 0 would reach the test's own process group.
			if n, err := strconv.Atoi(strings.TrimSpace(string(p))); err != nil || n <= 1 {
				t.Errorf("%s: g0run.pid holds %q, not a PID", name, p)
			} else if !proctest.Exited(n) {
				_ = syscall.Kill(n, syscall.SIGKILL)
				t.Errorf("%s: g0run %d still runs after x03lab.sh exited", name, n)
			}
		}
		if tc.fail != "" && !tc.after {
			if b, _ := os.ReadFile(filepath.Join(out, "call.exit")); string(b) != "143\n" {
				t.Errorf("%s: call.exit is %q, want 143, the call stopped by TERM", name, b)
			}
			_, err := os.Stat(filepath.Join(out, "controlterms-before.json"))
			if b, _ := os.ReadFile(calls); !errors.Is(err, fs.ErrNotExist) || strings.Contains(string(b), "kamcmd") || strings.Contains(string(b), "delete pods") {
				t.Errorf("%s: controlterms-before.json: %v, want none, and no read or restart after it:\n%s", name, err, b)
			}
		}
		if tc.after {
			var lost []string
			for _, f := range []string{"blockquarantines-after.json", "controller-after.json", "controller-after.log", "controlterms-after.json",
				"executor-after.log", "kamailio-candidates-after.txt", "kamailio-sets-after.txt", "leases-after.json", "ledgers-after.json",
				"relayepochs-after.json", "relays-after.json", "resourceclaims-after.json", "resourceslices-after.json", "setauthorities-after.json"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					lost = append(lost, f)
				}
			}
			if got := strings.Join(lost, " "); got != tc.lost {
				t.Errorf("%s: x03lab.sh left no %q, want none but %q", name, got, tc.lost)
			}
			if b, _ := os.ReadFile(filepath.Join(out, "call.exit")); string(b) != "0\n" {
				t.Errorf("%s: call.exit is %q, want g0run's 0: the driver waits for the call", name, b)
			}
			b, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			var failed []string
			for l := range strings.Lines(string(b)) {
				if _, step, ok := strings.Cut(l, "after the restart: "); ok {
					failed = append(failed, strings.TrimSuffix(step, " failed\n"))
				}
			}
			if got := strings.Join(failed, ", "); got != tc.steps {
				t.Errorf("%s: steps.txt says that %q failed, want %q", name, got, tc.steps)
			}
			if b, _ := os.ReadFile(filepath.Join(out, "marks.tsv")); strings.Contains(string(b), "controller-ready") == (tc.fail == "Ready") {
				t.Errorf("%s: marks.tsv is wrong on controller-ready:\n%s", name, b)
			}
		}
		if tc.rc != 0 || tc.after {
			continue
		}
		b, _ := os.ReadFile(calls)
		restart := map[string]string{"sigterm": "delete pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller",
			"sigkill": "ssh 10.78.0.12 sudo pkill -KILL -x voip-controller"}[tc.variant]
		showSets, dumpCands := "sh -c kamcmd rtpengine.show all && echo listed", "sh -c kamcmd htable.dump cand && echo listed"
		want := []string{`{"name":"relay-1","namespace":"voip-ns1"},"spec":{"nodeNames":["worker-a"]}}`, "wait -n voip-ns1 --for=condition=Ready pod/relay-1",
			"ssh 10.78.0.12 sudo crictl inspecti -q 'voip-controller:t'", "get nodes --watch", "logs -n voip-ns1 relay-1 -c relay", "logs -n voip-ns1 relay-1 -c relay", `{"name":"relay-2","namespace":"voip-ns2"},"spec":{"nodeNames":["worker-b"]}}`,
			`{"name":"relay-3","namespace":"voip-ns1"},"spec":{}}`, "pod relay-3 -o json", "pod relay-3 -o json", "get controlterms", showSets, dumpCands,
			restart, "g0run done", "get controlterms", showSets, dumpCands,
			"logs -n dra-voip-system -l app.kubernetes.io/name=voip-controller"}
		if !labfake.InOrder(string(b), want) || !strings.Contains(string(b), "g0run lab m01 -state "+state+" -out "+out+"/call ") ||
			!strings.Contains(string(b), " -duration 60s") {
			t.Errorf("%s: x03lab.sh's steps are not %q in order with relay-1's call of 60 s:\n%s", name, want, b)
		}
		for _, f := range []string{"variant", "marks.tsv", "controller-before.json", "leases-after.json",
			"relays-after.json", "ledgers-after.json", "relayepochs-after.json", "resourceslices-after.json", "blockquarantines-after.json",
			"resourceclaims-after.json", "controller-after.log", "controlterms-before.json", "controlterms-after.json",
			"setauthorities-before.json", "setauthorities-after.json", "executor-before.log", "executor-after.log", "nodes-watch.json", "nodes-whole"} {
			if _, err := os.Stat(filepath.Join(out, f)); err != nil {
				t.Errorf("%s: x03lab.sh left no %s: %v", name, f, err)
			}
		}
		for _, w := range []string{"before", "after"} {
			if b, _ := os.ReadFile(filepath.Join(out, "setauthorities-"+w+".json")); !bytes.Contains(b, []byte(`"claimUID": "u1"`)) {
				t.Errorf("%s: setauthorities-%s.json is %s, want the SetAuthorities", name, w, b)
			}
			for f, want := range map[string]string{"sets": "set 1001 relay-1\n", "candidates": "cand relay-1\n"} {
				if b, _ := os.ReadFile(filepath.Join(out, "kamailio-"+f+"-"+w+".txt")); string(b) != want {
					t.Errorf("%s: kamailio-%s-%s.txt is %q, want %q", name, f, w, b, want)
				}
			}
		}
		if b, _ := os.ReadFile(filepath.Join(out, "image-nodes.txt")); string(b) != "worker-b\n" {
			t.Errorf("%s: image-nodes.txt is %q, want worker-b, which has the image", name, b)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "call.exit")); string(b) != "0\n" {
			t.Errorf("%s: call.exit is %q, want g0run's 0: the driver waits for the call", name, b)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "controller-after.json")); !bytes.Contains(b, []byte(`"status": "True"`)) {
			t.Errorf("%s: controller-after.json is %s, want the new voip-controller Ready", name, b)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "marks.tsv")); !labfake.InOrder(string(b), []string{"restart\t", "controller-ready\t"}) {
			t.Errorf("%s: marks.tsv is %q, want restart and then controller-ready", name, b)
		}
	}
}

// d09p2lab.sh copies the node logs of both workers from before relay-a's
// call, restarts the DaemonSet during it, waits for two new Ready Pods, and
// leaves what the D09-P2 judge reads, also when the wait finds none.
func TestD09P2LabDriver(t *testing.T) {
	t.Parallel()
	kubectl := `case "$*" in *"get $(cat "$LAB_STATE/unread") -o json"*)
  [ ! -e "$LAB_STATE/restarted" ] || { touch "$LAB_STATE/identity-after"; exit 1; } ;;
esac
case "$*" in
*"get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node -o json"*)
  uid=old
  [ ! -e "$LAB_STATE/restarted" ] || uid=new
  for w in worker-a worker-b; do echo '{"metadata": {"uid": "'$uid-$w'"}, "spec": {"nodeName": "'$w'", "containers": [{"image": "dra-voip-node:t"}]},
    "status": {"conditions": [{"type": "Ready", "status": "True"}]}}'; done | jq -s '{kind: "PodList", items: .}' ;;
*"rollout restart -n dra-voip-system daemonset/dra-voip-node"*) touch "$LAB_STATE/restarted" ;;
*"get daemonset -n dra-voip-system dra-voip-node -o json"*)
  echo >>"$LAB_STATE/reads"
  n=1
  [ "$(wc -l <"$LAB_STATE/reads")" -lt 2 ] || [ -e "$LAB_STATE/stuck" ] || n=2
  echo '{"metadata": {"generation": 2}, "status": {"observedGeneration": 2, "desiredNumberScheduled": 2, "updatedNumberScheduled": '$n', "numberReady": 2}}' ;;
*"logs -n voip-ns1 relay-a -c relay"*) printf 'Confirmed peer address\n%.0s' 1 2 3 4 ;;
*"get node worker-a -o"*) echo 10.78.0.11 ;;
*"get node worker-b -o"*) echo 10.78.0.12 ;;
*"get nodes -o jsonpath"*) echo worker-a worker-b ;;
*"get nodes --watch"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "worker-a", "uid": "a", "resourceVersion": "7"}}}'; exec sleep 60 ;;
*"get nodes -o json --request-timeout=10s") echo '{"items": [{"metadata": {"uid": "a", "resourceVersion": "7"}}]}' ;;
*"get relayepochs -o json"*) echo '{"items": [{"metadata": {"name": "re-1"}, "spec": {"claimUID": "u1", "epoch": "e1"}}]}' ;;
*"get resourceslices -o json"*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1"}]}}]}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"pod relay-a -o jsonpath={.status.containerStatuses"*) echo containerd://cid ;;
*"create -f -"*) jq -c . >>"$LAB_STATE/calls" ;;
*) echo '{}' ;;
esac
`
	for _, tc := range []struct{ name, end, unread string }{{"rolled out", "rollout-done\t", ""}, {"stuck", "rollout-not-done\t", ""},
		{"RelayEpochs not read", "rollout-done\t", "relayepochs"}, {"ResourceSlices not read", "rollout-done\t", "resourceslices"}} {
		t.Run(tc.name, func(t *testing.T) {
			env, calls := labfake.Lab(t, kubectl)
			state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
			bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
			out := filepath.Join(t.TempDir(), "works")
			files := map[string]string{
				filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-d09p2"}`,
				filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\n" + callUntil(`[ -e "$LAB_STATE/identity-after" ]`) +
					"echo g0run done >>" + calls + "\n",
				filepath.Join(out, "x"):        "",
				filepath.Join(state, "unread"): cmp.Or(tc.unread, "nothing"),
				filepath.Join(bin, "ssh"): "#!/bin/bash\nfor a; do case $a in dravoip@*) h=${a#dravoip@} ;; esac; done\necho \"ssh $h ${@: -1}\" >>" + calls + "\ncat >/dev/null\n" +
					"case ${@: -1} in\n'sudo bash -s') printf 'relay 100 5\\nrtpengine 101 6\\ngate 777\\n'; [ ! -e \"$LAB_STATE/restarted\" ] || touch \"$LAB_STATE/identity-after\" ;;\n" +
					"*'cat /var/tmp/g3-nodelog.txt') echo \"the logs of $h\" ;;\n" +
					"'sudo journalctl -u kubelet --no-pager -o short-iso-precise --since @'[0-9]*) echo \"the journal of $h\" ;;\nesac\n",
			}
			if tc.name == "stuck" {
				files[filepath.Join(state, "stuck")] = ""
			}
			labfake.WriteFiles(t, files)
			log, err := os.Create(filepath.Join(state, "driver.log"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "d09p2lab.sh"), out)
			cmd.Env = append(os.Environ(), append(env, "D09P2_WAIT=4")...)
			cmd.Stdout, cmd.Stderr = log, log
			if err := errors.Join(cmd.Run(), log.Close()); err != nil {
				b, _ := os.ReadFile(log.Name())
				t.Fatalf("d09p2lab.sh: %v\n%s", err, b)
			}
			b, _ := os.ReadFile(calls)
			m, _ := os.ReadFile(filepath.Join(out, "marks.tsv"))
			if tc.unread != "" {
				if !labfake.InOrder(string(b), []string{"g0run done", "ssh 10.78.0.11 sudo cat"}) || !strings.Contains(string(m), tc.end) || strings.Contains(string(m), "identity-after") {
					t.Errorf("marks.tsv is %q, want %q without identity-after; the steps are:\n%s", m, tc.end, b)
				}
				return
			}
			unit := " sudo systemd-run --unit=g3-nodelog perl /tmp/g3-nodelog.pl /var/log/pods /var/tmp/g3-nodelog.txt\n"
			want := []string{`{"name":"relay-a","namespace":"voip-ns1"},"spec":{"nodeNames":["worker-a"]}}`, "ssh 10.78.0.11" + unit, "ssh 10.78.0.12" + unit,
				"ssh 10.78.0.11 sudo bash -s", "rollout restart -n dra-voip-system daemonset/dra-voip-node", "get daemonset", "get daemonset",
				"ssh 10.78.0.11 sudo bash -s", "g0run done", "ssh 10.78.0.11 sudo cat", "ssh 10.78.0.12 sudo cat"}
			if !labfake.InOrder(string(b), want) || !strings.Contains(string(b), " -out "+out+"/call-a ") || !strings.Contains(string(b), " -duration 240s") {
				t.Errorf("d09p2lab.sh's steps are not %q in order with relay-a's call of 240 s:\n%s", want, b)
			}
			if !labfake.InOrder(string(m), []string{"identity-before\t", "rollout\t", tc.end, "identity-after\t"}) {
				t.Errorf("marks.tsv is %q, want identity-before, rollout, %q and identity-after", m, tc.end)
			}
			for f, want := range map[string]string{"node-pods-before.json": "old-worker-b", "node-pods-after.json": "new-worker-b",
				"identity-after.txt": "epoch re-1 e1\ntaints \nrelay 100 5\nrtpengine 101 6\ngate 777\n", "image-nodes.txt": "worker-a\nworker-b\n", "nodes-whole": "",
				"nodes-watch.json": "worker-a", "node-log-worker-a.txt": "the logs of 10.78.0.11", "node-log-worker-b.txt": "the logs of 10.78.0.12",
				"kubelet-worker-a.log": "the journal of 10.78.0.11", "kubelet-worker-b.log": "the journal of 10.78.0.12"} {
				if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
					t.Errorf("%s is %q, %v; want %q in it", f, b, err, want)
				}
			}
		})
	}
}

// callUntil is the shell code of a fake call that lasts until cond holds or
// a signal stops it. After about five minutes it ends by itself with 99, so
// that a driver that only waits for it fails the test and does not hang.
func callUntil(cond string) string {
	return "i=0\nuntil " + cond + "; do [ $((i += 1)) -le 3000 ] || exit 99; sleep 0.1; done\n"
}

// d08Kubectl is the fake cluster of D08's lab driver: relay-a on block b1
// of worker-a with claim u1, relay-c on b2 with u3, relay-b Pending in
// voip-ns2 until relay-a's Pod is deleted, for want of a block from the
// second read on, and then on b1 of worker-a with claim u2, dra-voip-node's
// Pod on worker-a replaced by pod/new, which registers in boot b1, and
// worker-b's block, also named b1, free.
const d08Kubectl = `count() { echo >>"$LAB_STATE/$1"; wc -l <"$LAB_STATE/$1"; }
case "$*" in
*"-n voip-ns1 resourceclaim -o json claim-c"*)
  echo '{"metadata": {"uid": "u3"}, "status": {"allocation": {"devices": {"results": [{"device": "b2"}]}}}}' ;;
*"-n voip-ns1 resourceclaim -o json claim"*)
  echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"-n voip-ns2 resourceclaim -o json claim"*)
  if [ -e "$LAB_STATE/relay-a-gone" ]; then
    echo '{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}'
  else echo '{"metadata": {"uid": "u2"}, "status": {}}'; fi ;;
*"pod relay-c "*resourceClaimStatuses*) echo claim-c ;;
*resourceClaimStatuses*) echo claim ;;
*"get relayepochs -o json"*) echo '{"items": [{"metadata": {"name": "re-1"}, "spec": {"claimUID": "u1", "epoch": "e1"}},
  {"metadata": {"name": "re-3"}, "spec": {"claimUID": "u3", "epoch": "e3"}}]}' ;;
*"get resourceslices -o json"*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": [{"key": "dra.voip/state", "value": "Serving"}]}, {"name": "b2"}]}},
  {"spec": {"nodeName": "worker-b", "devices": [{"name": "b1"}]}}]}' ;;
*setauthorities*)
  echo '{"items": [{"spec": {"claimUID": "u3", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
  {"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
  {"spec": {"claimUID": "u2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"delete -n voip-ns1 pod/relay-a"*) touch "$LAB_STATE/relay-a-gone" ;;
*"pod relay-a --ignore-not-found -o name"*) [ -e "$LAB_STATE/relay-a-gone" ] || echo pod/relay-a ;;
*"pod relay-b -o jsonpath={.spec.nodeName}"*) [ ! -e "$LAB_STATE/relay-a-gone" ] || echo worker-a ;;
*"get endpointownerships,relayepochs,resourceslices -o json"*) echo '{"items": [{"kind": "EndpointOwnership", "status": {}}]}' ;;
*"pod relay-b -o json"*)
  why="3 cannot allocate all claims"
  [ "$(count pending)" -gt 1 ] || why="3 Insufficient cpu"
  echo '{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
  "message": "0/3 nodes are available: '"$why"'."}]}}' ;;
*"pod relay-"[ac]" -o jsonpath={.status.containerStatuses"*) echo containerd://cid ;;
*"logs -n voip-ns1 relay-c -c relay"*) printf 'Confirmed peer address\n%.0s' 1 2 3 4 ;;
*"logs -n voip-ns1 relay-a -c relay"*) [ "$(count media)" -lt 2 ] || printf 'Confirmed peer address\n%.0s' 1 2 3 4 ;;
*"get node worker-a -o jsonpath={.status.nodeInfo.bootID}"*) echo b1 ;;
*"get node worker-a -o jsonpath={.status.addresses"*) echo 10.78.0.11 ;;
*"get nodes worker-a --watch"*)
  trap 'kill $!; touch "$LAB_STATE/unwatched"; exit' TERM
  sleep 60 &
  echo '{"type": "ADDED", "object": {"metadata": {"name": "worker-a", "uid": "a", "resourceVersion": "7"}}}'; wait ;;
*"get nodes worker-a -o json --request-timeout=10s") echo '{"metadata": {"uid": "a", "resourceVersion": "7"}}' ;;
*"pod/old -o jsonpath={.spec.containers[0].image}"*) echo dra-voip-node:t ;;
*"--field-selector spec.nodeName=worker-a -o name"*) if [ -e "$LAB_STATE/deleted" ]; then echo pod/new; else echo pod/old; fi ;;
*"delete -n dra-voip-system pod/old"*) touch "$LAB_STATE/deleted" ;;
*"logs -n dra-voip-system pod/new"*) echo 'dravoip-event {"kind": "register-result", "bootID": "b1", "data": {"attempt": 1}}'
  echo 'dravoip-event {"kind": "relay-connected", "data": {"claim": "u1", "epoch": "e1"}}'
  echo 'dravoip-event {"kind": "relay-connected", "data": {"claim": "u3", "epoch": "e3"}}' ;;
*"logs -n dra-voip-system pod/old"*)
  echo 'dravoip-event {"kind": "relay-connected", "data": {"claim": "u1", "epoch": "e1"}}'
  echo 'dravoip-event {"kind": "relay-connected", "data": {"claim": "u3", "epoch": "e3"}}' ;;
*"get -n dra-voip-system pod/old -o json"*)
  n=0
  [ ! -e "$LAB_STATE/acted" ] || n=1
  echo '{"metadata": {"name": "node-old"}, "status": {"containerStatuses": [{"restartCount": '$n'}]}}' ;;
*"create -f -"*) jq -c . >>"$LAB_STATE/calls" ;;
*) echo '{}' ;;
esac
`

// d08Lab is a fake lab for D08's lab driver, with kubectl answering by the
// shell code first, which exits for what it answers, and then as
// d08Kubectl, where relay-a's media show from the second read of its log.
// Its g0run's calls lose no packet, and call-a lasts until relay-a's
// identity is read after the restart; ssh reads that identity on worker-a.
// The files lost-call-a, lost-call-b, nogate, changed and unread of the
// state make that call lose a packet, the identity lack its gate, and the
// identity after the restart differ or not be read.
// It returns the driver's environment, the calls file and OUT.
func d08Lab(t *testing.T, first string, files ...string) (env []string, calls, out string) {
	t.Helper()
	env, calls = labfake.Lab(t, first+d08Kubectl)
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	out = filepath.Join(t.TempDir(), "node-pod-deleted")
	for _, f := range files {
		labfake.WriteFiles(t, map[string]string{filepath.Join(state, f): ""})
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-d08"}`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\n[ \"$1\" != judge ] || exit 0\nwhile [ $# -gt 0 ]; do [ \"$1\" != -out ] || o=$2; shift; done\n" +
			"lost=0\n[ ! -e \"$LAB_STATE/lost-${o##*/}\" ] || lost=1\nmkdir -p \"$o\"\n" +
			"more=', {\"loss\": {\"endToEnd\": {\"denominator\": 10, \"lost\": 0}}}, {\"loss\": {\"endToEnd\": {\"denominator\": 10, \"lost\": 0}}}'\n" +
			"echo '{\"directions\": [{\"loss\": {\"endToEnd\": {\"denominator\": 10, \"lost\": '$lost'}}}, {\"loss\": {\"endToEnd\": {\"denominator\": 10, \"lost\": 0}}}'\"$more\"']}' >\"$o/run.json\"\n" +
			callUntil(`[ -e "$LAB_STATE/identity-after" ]`),
		filepath.Join(out, "x"): "",
		filepath.Join(bin, "ssh"): "#!/bin/bash\nfor a; do case $a in dravoip@*) h=$a ;; esac; done\necho \"ssh $h ${@: -1}\" >>" + calls + "\nin=$(cat)\n" +
			"case ${@: -1} in\n*'pkill -KILL -x dra-voip-node' | *'systemctl restart '*) touch \"$LAB_STATE/acted\" ;;\n" +
			"*InvocationID*) if [ -e \"$LAB_STATE/acted\" ]; then echo bb; else echo aa; fi ;;\nesac\n" +
			"if [[ ${@: -1} == 'sudo bash -s' && $in == 'relay_ident ()'*$'\\n''relay_ident cid' ]]; then\n  pid=100\n  [ ! -e \"$LAB_STATE/deleted\" ] || [ ! -e \"$LAB_STATE/unread\" ] || exit 1\n  [ ! -e \"$LAB_STATE/deleted\" ] || [ ! -e \"$LAB_STATE/changed\" ] || pid=200\n" +
			"  printf 'relay %s 5\\nrtpengine 101 6\\n' $pid\n  [ -e \"$LAB_STATE/nogate\" ] || echo 'gate 777'\n  [ ! -e \"$LAB_STATE/deleted\" ] && [ ! -e \"$LAB_STATE/acted\" ] || touch \"$LAB_STATE/identity-after\"\nfi\n",
	})
	return append(env, "D08_SETTLE=2", "D08_KUBELET=0", "D08_CONNECT=1", labfake.FastSleep(t)), calls, out
}

// runD08 runs d08lab.sh on env into out, with its output in a file, not a
// pipe: a call left running would keep the pipe open until it ends.
func runD08(t *testing.T, env []string, out string) ([]byte, error) {
	t.Helper()
	log, err := os.Create(filepath.Join(t.TempDir(), "driver.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "d08lab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = log, log
	err = errors.Join(cmd.Run(), log.Close())
	b, _ := os.ReadFile(log.Name())
	return b, err
}

// d08lab.sh lists relay-a and relay-c, then relay-b Pending for want of a
// block, and during the calls through both replaces dra-voip-node's Pod on
// worker-a, waits for the new one to be Ready, and reads both relays'
// identity before and after; then it deletes relay-a, and once relay-b runs
// on relay-a's block, calls through relay-b and relay-c, which stays.
func TestD08LabDriver(t *testing.T) {
	t.Parallel()
	env, calls, out := d08Lab(t, "")
	if b, err := runD08(t, env, out); err != nil {
		t.Fatalf("d08lab.sh: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(calls)
	want := []string{`{"name":"relay-a","namespace":"voip-ns1"},"spec":{"nodeNames":["worker-a"]}}`, "wait -n voip-ns1 --for=condition=Ready pod/relay-a",
		`{"name":"relay-c","namespace":"voip-ns1"},"spec":{"nodeNames":["worker-a"]}}`, "wait -n voip-ns1 --for=condition=Ready pod/relay-c",
		`{"name":"relay-b","namespace":"voip-ns2"},"spec":{"nodeNames":["worker-a"]}}`, "pod relay-b -o json\n", "pod relay-b -o json\n",
		"ssh dravoip@10.78.0.11 sudo crictl inspecti -q 'dra-voip-node:t'", "get nodes worker-a --watch",
		"logs -n voip-ns1 relay-a -c relay", "ssh dravoip@10.78.0.11 sudo bash -s", "delete -n dra-voip-system pod/old", "logs -n dra-voip-system pod/new",
		"wait -n dra-voip-system --for=condition=Ready pod/new", "ssh dravoip@10.78.0.11 sudo bash -s",
		"g0run judge -dir " + out + "/call-a -oracle ", "delete -n voip-ns1 pod/relay-a", "-n voip-ns2 resourceclaim -o json claim", "pod relay-a --ignore-not-found -o name",
		"wait -n voip-ns2 --for=condition=Ready pod/relay-b", "get endpointownerships,relayepochs,resourceslices -o json",
		"get setauthorities -o json", "-out " + out + "/call-b "}
	if !labfake.InOrder(string(b), want) || !strings.Contains(string(b), " -out "+out+"/call-a ") || strings.Count(string(b), "pod/relay-b") != 1 || strings.Contains(string(b), "delete -n voip-ns1 pod/relay-c") {
		t.Errorf("d08lab.sh's steps are not %q in order with the first calls, one wait for relay-b to be Ready and relay-c kept:\n%s", want, b)
	}
	for call, args := range map[string]string{"call-a": " -duration 60s\n", "call-b": " -duration 20s\n"} {
		if !slices.ContainsFunc(slices.Collect(strings.Lines(string(b))), func(l string) bool {
			return strings.Contains(l, " -out "+out+"/"+call+" ") && strings.HasSuffix(l, args) &&
				strings.Contains(l, "g0run lab variant -case crosstalk -variant different-relay -purpose check -oracle ")
		}) {
			t.Errorf("d08lab.sh ran no %s with%s:\n%s", call, args, b)
		}
	}
	for relay, want := range map[string]string{"": "epoch re-1 e1\ntaints dra.voip/state=Serving\n", "-relay-c": "epoch re-3 e3\ntaints \n"} {
		before, _ := os.ReadFile(filepath.Join(out, "identity-before"+relay+".txt"))
		after, _ := os.ReadFile(filepath.Join(out, "identity-after"+relay+".txt"))
		if string(before) != want+"relay 100 5\nrtpengine 101 6\ngate 777\n" || string(after) != string(before) {
			t.Errorf("identity before%s %q, after %q, want the relay's five lines twice", relay, before, after)
		}
	}
	m, _ := os.ReadFile(filepath.Join(out, "marks.tsv"))
	if !labfake.InOrder(string(m), []string{"relay-b-pending\t", "identity-before\t", "node-delete\t", "node-ready\t", "identity-after\t"}) {
		t.Errorf("marks.tsv is %q, want relay-b-pending, identity-before, node-delete, node-ready, identity-after", m)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "image-nodes.txt")); string(b) != "worker-a\n" {
		t.Errorf("image-nodes.txt is %q, want worker-a, which has the image", b)
	}
	if _, err := os.Stat(filepath.Join(out, "nodes-whole")); err != nil {
		t.Errorf("d08lab.sh ended its watch of worker-a early: %v", err)
	}
	for _, f := range []string{"call-a.exit", "call-b.exit"} {
		if b, _ := os.ReadFile(filepath.Join(out, f)); string(b) != "0\n" {
			t.Errorf("%s is %q, want g0run's 0", f, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(out, "summary", "4-relay-b.json")); !bytes.Contains(b, []byte("EndpointOwnership")) {
		t.Errorf("summary/4-relay-b.json is %q, want the records once relay-b holds the block", b)
	}
}

// The watch of worker-a is whole also when relay-a cannot be read after the
// wait for the new Pod: d08-node-ready is judged from it.
func TestD08LabDriverWatch(t *testing.T) {
	t.Parallel()
	env, _, out := d08Lab(t, "", "unread")
	if b, err := runD08(t, env, out); err == nil {
		t.Fatalf("d08lab.sh succeeded without relay-a's identity:\n%s", b)
	}
	m, _ := os.ReadFile(filepath.Join(out, "marks.tsv"))
	if !strings.Contains(string(m), "node-ready\t") || strings.Contains(string(m), "identity-after\t") {
		t.Errorf("marks.tsv is %q, want node-ready and no identity-after", m)
	}
	if _, err := os.Stat(filepath.Join(out, "nodes-whole")); err != nil {
		t.Error(err)
	}
}

// Each other variant does its act between the two reads of relay-a, leaves
// dra-voip-node's Pod and writes what the judge takes the act from.
func TestD08LabVariants(t *testing.T) {
	t.Parallel()
	for variant, act := range map[string]string{"node-sigkill": "sudo pkill -KILL -x dra-voip-node",
		"kubelet-restarted": "sudo systemctl restart kubelet", "containerd-restarted": "sudo systemctl restart containerd"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			env, calls, out := d08Lab(t, "")
			if b, err := runD08(t, append(env, "D08_VARIANT="+variant), out); err != nil {
				t.Fatalf("d08lab.sh: %v\n%s", err, b)
			}
			b, _ := os.ReadFile(calls)
			want := []string{"ssh dravoip@10.78.0.11 sudo bash -s", "get blockquarantines -o json", "ssh dravoip@10.78.0.11 " + act,
				"wait -n dra-voip-system --for=condition=Ready pod/old", "ssh dravoip@10.78.0.11 sudo bash -s", "get blockquarantines -o json"}
			if !labfake.InOrder(string(b), want) || strings.Contains(string(b), "delete -n dra-voip-system") {
				t.Errorf("the steps are not %q in order without a deletion of dra-voip-node:\n%s", want, b)
			}
			files := map[string]string{"variant": variant + "\n", "relay-protocol": "2\n"}
			if variant != "node-sigkill" {
				files["unit-before.txt"], files["unit-after.txt"] = "aa\n", "bb\n"
			}
			for f, want := range files {
				if b, _ := os.ReadFile(filepath.Join(out, f)); string(b) != want {
					t.Errorf("%s is %q, want %q", f, b, want)
				}
			}
			for _, f := range []string{"node-before.json", "node-after.json", "resourceslices-after.json", "relayepochs-after.json", "node-after.log"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	env, _, out := d08Lab(t, "")
	if b, err := runD08(t, append(env, "D08_VARIANT=node-gone"), out); err == nil || !strings.Contains(string(b), "is no variant of D08 on the lab") {
		t.Errorf("d08lab.sh with a variant it does not have: %v\n%s", err, b)
	}
}

// The upgrades go from the installed dra-voip-node to the stage's during
// relay-a's call, and back with helm upgrade, as the install's revision has
// the ControlTerm. The rollout ends before the next step. Each step's exit
// code is kept, also of a helm or a rollout that fails.
func TestD08LabUpgrades(t *testing.T) {
	t.Parallel()
	const set = "--reuse-values --set images.node="
	const upgrade, back = set + "localhost/dra-voip/dra-voip-node@sha256:aa ", set + "dra-voip-node:t "
	for _, tc := range []struct {
		variant, length, fails string
		// The rollout that fails, counting from 1.
		rollout int
		helm    []string
		codes   string
	}{
		{"node-upgraded", "180s", "", 0, []string{upgrade}, "0\n"},
		{"node-rolled-back", "300s", "", 0, []string{upgrade, back, upgrade}, "0\n0\n0\n"},
		{"node-rolled-back", "300s", back, 0, []string{upgrade, back, upgrade}, "0\n1\n0\n"},
		{"node-rolled-back", "300s", "", 2, []string{upgrade, back, upgrade}, "0\n1\n0\n"},
	} {
		t.Run(fmt.Sprintf("%s fails %q, rollout %d", tc.variant, tc.fails, tc.rollout), func(t *testing.T) {
			t.Parallel()
			env, calls, out := d08Lab(t, fmt.Sprintf(`case "$*" in *" rollout status "*) echo >>"$LAB_STATE/rollouts"; [ "$(wc -l <"$LAB_STATE/rollouts")" -ne %d ]; exit ;; esac
`, tc.rollout))
			bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(strings.TrimPrefix(env[2], "STAGE="), "images.env"): "NODE=localhost/dra-voip/dra-voip-node:new\n",
				filepath.Join(out, "images-worker-a.txt"):                         "localhost/dra-voip/dra-voip-node:new sha256:aa\n",
				filepath.Join(bin, "helm"):                                        "#!/bin/sh\necho \"helm $*\" >>" + calls + "\ntouch \"$LAB_STATE/deleted\"\ncase \" $*\" in *'" + cmp.Or(tc.fails, "no such") + "'*) exit 1 ;; esac\n",
			})
			b, err := runD08(t, append(env, "D08_VARIANT="+tc.variant), out)
			failed := tc.fails != "" || tc.rollout != 0
			if (err != nil) != failed {
				t.Fatalf("d08lab.sh: %v\n%s", err, b)
			}
			b, _ = os.ReadFile(calls)
			want := []string{"ssh dravoip@10.78.0.11 sudo bash -s"}
			for _, h := range tc.helm {
				// The fake helm that fails leaves no rollout to wait for.
				want = append(want, h)
				if h != tc.fails {
					want = append(want, "rollout status -n dra-voip-system daemonset/dra-voip-node --timeout=150s\n")
				}
			}
			want = append(want, "wait -n dra-voip-system --for=condition=Ready pod/new")
			if !labfake.InOrder(string(b), want) || strings.Count(string(b), "helm ") != len(tc.helm) || !strings.Contains(string(b), " -duration "+tc.length+"\n") {
				t.Errorf("the steps are not %q in order in a call of %s:\n%s", want, tc.length, b)
			}
			if b, _ := os.ReadFile(filepath.Join(out, "helm-rc.txt")); string(b) != tc.codes {
				t.Errorf("helm-rc.txt is %q, want %q", b, tc.codes)
			}
			if b, _ := os.ReadFile(filepath.Join(out, "steps.txt")); failed && !strings.Contains(string(b), "demo: helm failed; see ") {
				t.Errorf("steps.txt is %q, want that helm failed", b)
			}
			for _, step := range []string{"node-step-1.json", "node-step-2.json"} {
				if _, err := os.Stat(filepath.Join(out, step)); (err == nil) != (len(tc.helm) == 3) {
					t.Errorf("%s: %v", step, err)
				}
			}
		})
	}
}

// A failed step leaves its reason and the step it stopped at in steps.txt
// as handover.sh does, so the D08 judge reads lab runs as kind runs. One
// during relay-a's call stops the call, whose exit is kept, and the watch
// of worker-a. When the new dra-voip-node is not Ready, relay-a's call goes
// on to its end.
func TestD08LabDriverStops(t *testing.T) {
	t.Parallel()
	const restart = "the calls through both relays and the restart of dra-voip-node"
	for _, tc := range []struct {
		first, reason, step string
		files               []string
		// A mark the run must not have, and a file of OUT it must not have.
		unmarked, absent string
	}{
		{first: `*"-n voip-ns2 resourceclaim -o json claim"*) echo '{"status": {"allocation": {}}}'; exit 0 ;;`,
			reason: "relay-b's claim is allocated", step: "relay-b waits"},
		{first: `*"get resourceslices -o json"*) echo '{"items": [{"spec": {"nodeName": "worker-b", "devices": [{"name": "b1", "taints": [{}]}]}}]}'; exit 0 ;;`,
			reason: "a block of worker-b is not free", step: "relay-b waits"},
		{first: `*"wait -n dra-voip-system --for=condition=Ready pod/new"*) exit 1 ;;
  *"get -n dra-voip-system pod/new -o json"*) echo '{"metadata": {"name": "node-new"}}'; exit 0 ;;`,
			reason: "dra-voip-node's Pod on worker-a is not Ready", step: restart, unmarked: "node-ready"},
		{first: `*"delete -n dra-voip-system pod/old"*) exit 1 ;;`,
			reason: "dra-voip-node's Pod on worker-a was not replaced", step: restart, unmarked: "node-ready"},
		{first: `*"logs -n dra-voip-system pod/new"*) echo 'dravoip-event {"kind": "register-result", "bootID": "b1", "data": {"attempt": 1}}'; exit 0 ;;`,
			reason: "a relay did not connect to dra-voip-node again", step: restart},
		{first: `*"logs -n dra-voip-system pod/new"*) echo 'dravoip-event {"kind": "register-result", "bootID": "b1", "data": {"attempt": 1}}'
  echo 'dravoip-event {"kind": "relay-connected", "data": {"claim": "u1", "epoch": "e1"}}'; exit 0 ;;`,
			reason: "a relay did not connect to dra-voip-node again", step: restart},
		{files: []string{"nogate"}, reason: "a relay has not one gate", step: restart},
		{files: []string{"changed"}, reason: "a relay changed in the restart of dra-voip-node", step: restart},
		{first: `*"get resourceslices -o json"*) t='[]'; [ ! -e "$LAB_STATE/deleted" ] || t='[{"key": "k", "value": "v"}]'
  echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1"}, {"name": "b2", "taints": '"$t"'}]}}, {"spec": {"nodeName": "worker-b", "devices": [{"name": "b1"}]}}]}'; exit 0 ;;`,
			reason: "a relay changed in the restart of dra-voip-node", step: restart},
		{files: []string{"lost-call-a"}, reason: "packets of the calls through relay-a and relay-c were lost", step: restart},
		{first: `*"pod relay-a --ignore-not-found -o name"*) echo pod/relay-a; exit 0 ;;`,
			reason: "voip-controller created relay-a again", step: "relay-a's end"},
		// The D08 judge reads relay-b as kept on the block when summary/4-relay-b.json exists.
		{first: `*"wait -n voip-ns2 --for=condition=Ready pod/relay-b"*) exit 1 ;;`, reason: "relay-b is not Ready", step: "relay-b takes the block",
			absent: "summary/4-relay-b.json"},
		{first: `*"pod relay-b -o jsonpath={.spec.nodeName}"*) echo worker-b; exit 0 ;;`,
			reason: "relay-b runs on worker-b with b1, not on worker-a with b1", step: "relay-b takes the block", absent: "summary/4-relay-b.json"},
		{first: `*"-n voip-ns2 resourceclaim -o json claim"*) [ -e "$LAB_STATE/relay-a-gone" ] || { echo '{"metadata": {"uid": "u2"}, "status": {}}'; exit 0; }
  echo '{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b2"}]}}}}'; exit 0 ;;`,
			reason: "relay-b runs on worker-a with b2, not on worker-a with b1", step: "relay-b takes the block", absent: "summary/4-relay-b.json"},
		{files: []string{"lost-call-b"}, reason: "packets of the calls through relay-b and relay-c were lost", step: "the calls through relay-b and relay-c"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			first := ""
			if tc.first != "" {
				first = "case \"$*\" in " + tc.first + " esac\n"
			}
			env, _, out := d08Lab(t, first, tc.files...)
			if b, err := runD08(t, env, out); err == nil {
				t.Fatalf("d08lab.sh succeeded, want %q:\n%s", tc.reason, b)
			}
			b, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			if n := len(lines); n < 2 || !strings.HasPrefix(lines[n-2], "demo: "+tc.reason) || lines[n-1] != "demo: stopped at: "+tc.step {
				t.Errorf("steps.txt ends %q, want the reason %q and then the step %q", b, tc.reason, tc.step)
			}
			if _, err := os.Stat(filepath.Join(out, "nodes-whole")); strings.HasSuffix(tc.reason, "is not Ready") && tc.step == restart && err != nil {
				t.Errorf("%s: no nodes-whole, which the judge needs to fail the run: %v", tc.reason, err)
			}
			if tc.step == restart {
				if b, err := os.ReadFile(filepath.Join(out, "call-a.exit")); err != nil {
					t.Errorf("%s: no call-a.exit, want relay-a's call stopped and its exit kept: %v", tc.reason, err)
				} else {
					want := "0\n"
					if strings.Contains(tc.reason, "not replaced") {
						want = "143\n" // stopped by TERM
					}
					if string(b) != want {
						t.Errorf("%s: call-a.exit is %q, want %q", tc.reason, b, want)
					}
				}
				unwatched := filepath.Join(strings.TrimPrefix(env[1], "LAB_STATE="), "unwatched")
				_, err := os.Stat(unwatched)
				for end := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(end); _, err = os.Stat(unwatched) {
					time.Sleep(50 * time.Millisecond) //nolint:forbidigo // poll interval
				}
				if err != nil {
					t.Errorf("%s: d08lab.sh left its watch of worker-a running", tc.reason)
				}
			}
			m, _ := os.ReadFile(filepath.Join(out, "marks.tsv"))
			if tc.unmarked != "" && strings.Contains(string(m), tc.unmarked+"\t") {
				t.Errorf("%s: marks.tsv has %s:\n%s", tc.reason, tc.unmarked, m)
			}
			if strings.HasSuffix(tc.reason, "Pod on worker-a is not Ready") {
				// D08's judge tells a wait that failed by these.
				if !labfake.InOrder(string(m), []string{"node-delete\t", "node-wait\t", "node-not-ready\t", "identity-after\t"}) {
					t.Errorf("%s: marks.tsv is %q, want node-wait and node-not-ready between node-delete and identity-after", tc.reason, m)
				}
				if p, _ := os.ReadFile(filepath.Join(out, "node-pod-after.json")); !strings.Contains(string(p), `"node-new"`) {
					t.Errorf("%s: node-pod-after.json is %q, want the new Pod", tc.reason, p)
				}
			}
			if _, err := os.Stat(filepath.Join(out, tc.absent)); tc.absent != "" && err == nil {
				t.Errorf("%s: %s exists", tc.reason, tc.absent)
			}
		})
	}
}

// t01.sh makes relay-1 on worker-a a candidate and places its call over
// the G2 path with the stage's g0run, under the run's mark and the lab
// lock on fd 3; OUT keeps the call's inputs and the objects at its end. A
// relay that never becomes Ready, or never a candidate, gets no call, and
// T01's judge fails the run.
func TestT01LabDriver(t *testing.T) {
	for _, tc := range []struct {
		name            string
		waitRC, g0runRC string
		candidate       bool
		ready           runjson.JudgmentResult // t01-ready without a call
	}{{"ready", "0", "0", true, ""}, {"a failed call", "0", "1", true, ""}, {"never Ready", "1", "0", true, "fail"}, {"never a candidate", "0", "0", false, "holds"}} {
		t.Run(tc.name, func(t *testing.T) {
			// A Pod that never became Ready is not read either.
			pod := `echo '{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}'`
			if tc.waitRC != "0" {
				pod = "exit 1"
			}
			kubectl := `case "$*" in
*"pod relay-1 -o json") ` + pod + ` ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": ` + strconv.FormatBool(tc.candidate) + `, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"create -f -"*) cat >/dev/null ;;
*"wait -n voip-ns1"*) exit ` + tc.waitRC + ` ;;
*) echo '{}' ;;
esac
`
			env, calls := labfake.Lab(t, kubectl)
			state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
			out := filepath.Join(t.TempDir(), "relay-ready")
			// g0run lists what OUT holds as the call starts.
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-relay-ready"}`,
				filepath.Join(stage, "bin", "g0run"):                 "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\nls " + out + " >>" + calls + "\nexit " + tc.g0runRC + "\n",
				filepath.Join(out, "x"):                              "",
			})
			// The clock of the driver's shell moves only when it sleeps, so
			// the case without a candidate waits out g2_relay's 120 s at once.
			clock := filepath.Join(t.TempDir(), "clock.sh")
			labfake.WriteFiles(t, map[string]string{clock: "unset SECONDS\nSECONDS=0\nsleep() { SECONDS=$((SECONDS + $1)); }\n"})
			cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "t01.sh"), out)
			cmd.Env = append(append(os.Environ(), env...), "BASH_ENV="+clock)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("t01.sh: %v\n%s", err, b)
			}
			if _, err := os.Stat(filepath.Join(out, "pod.json")); err != nil {
				t.Errorf("t01.sh left no pod.json: %v", err)
			}
			b, _ := os.ReadFile(calls)
			if n := strings.Count(string(b), "get setauthorities"); !tc.candidate && n != 61 {
				t.Errorf("t01.sh read SetAuthorities %d times, want 61: every 2 s for 120 s", n)
			}
			if steps, _ := os.ReadFile(filepath.Join(out, "steps.txt")); !tc.candidate && !strings.Contains(string(steps), "not within 120 s: ") {
				t.Errorf("steps.txt is %q, want a wait of 120 s that ended without a candidate", steps)
			}
			if tc.ready != "" {
				obs, err := g3.T01(out)
				if pod, _ := os.ReadFile(filepath.Join(out, "pod.json")); !json.Valid(pod) {
					t.Errorf("pod.json %q is not JSON", pod)
				}
				if strings.Contains(string(b), "g0run") || err != nil || len(obs) != 2 || obs[0].Result != tc.ready || obs[1].Kind != "t01-call" || obs[1].Result != "fail" {
					t.Errorf("T01: %+v, %v, want t01-ready %s, t01-call fail and no call:\n%s", obs, err, tc.ready, b)
				}
				return
			}
			want := []string{"create -f -", "wait -n voip-ns1 --for=condition=Ready pod/relay-1", "get setauthorities",
				"g0run lab m01 -state " + state + " -out " + out + "/call -lock-fd 3 -g2 " + out + " -g2-mark g3-relay-ready -duration 20s\n",
				"\nendpointownerships.json\n", "\nrelayepochs.json\n"}
			if !labfake.InOrder(string(b), want) {
				t.Errorf("t01.sh's steps are not in the order %q:\n%s", want, b)
			}
			for _, f := range []string{"call-relayepochs.json", "call-endpointownerships.json", "call-setauthorities.json", "call-controlterms.json"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Errorf("t01.sh left no %s: %v", f, err)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(out, "call.exit")); string(b) != tc.g0runRC+"\n" {
				t.Errorf("call.exit = %q, want g0run's %s", b, tc.g0runRC)
			}
		})
	}
}

// d03lab.sh creates relay-2 once relay-1 is on a node, or after 30 looks,
// 2 s apart. A watch that ended, or whose events do not reach the last
// version, leaves its marker out, and only its own.
func TestD03LabDriver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, node string
		ended      string // the watch that ends early
		behind     string // the watch that lacks the last version
		looks      int
		absent     string
	}{
		{"whole", "worker-a", "none", "none", 1, ""},
		{"relay-1 on no node", "", "none", "none", 30, ""},
		{"node watch ended", "worker-a", "nodes", "none", 1, "node-watch-whole"},
		{"node watch behind", "worker-a", "none", "nodes", 1, "node-watch-whole"},
		{"slice watch ended", "worker-a", "resourceslices", "none", 1, "watch-whole"},
		{"slice watch behind", "worker-a", "none", "resourceslices", 1, "watch-whole"},
		{"Pod watch ended", "worker-a", "pods", "none", 1, "watch-whole"},
		{"Pod watch behind", "worker-a", "none", "pods", 1, "watch-whole"},
	} {
		t.Run(tc.name, func(t *testing.T) { d03Lab(t, tc.node, tc.ended, tc.behind, tc.looks, tc.absent) })
	}
}

func d03Lab(t *testing.T, node, ended, behind string, looks int, absent string) {
	const at1 = `{"metadata": {"uid": "u1", "resourceVersion": "1"}}`
	kubectl := `case "$*" in
*"get ` + ended + ` "*"--watch"*) echo '{"type": "ADDED", "object": ` + at1 + `}' ;;
*"--watch"*) echo '{"type": "ADDED", "object": ` + at1 + `}'; exec sleep 60 ;;
*"get ` + behind + ` "*) echo '{"items": [` + strings.Replace(at1, `"1"`, `"2"`, 1) + `]}' ;;
*"--field-selector spec.nodeName=worker-a -o json"* | *"get pods -n voip-ns1 -o json"*) echo '{"items": [` + at1 + `]}' ;;
*"get nodes worker-a -o json"*) echo '` + at1 + `' ;;
*"pod relay-1 --ignore-not-found"*) echo "` + node + `" ;;
*"pod relay-"*) echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*"get resourceslices -o json"*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"taints": [{}]}]}}]}' ;;
*"logs "*"--previous"*) echo killed ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	noSleep := filepath.Join(t.TempDir(), "no-sleep.sh")
	labfake.WriteFiles(t, map[string]string{noSleep: "sleep() { :; }\n", filepath.Join(bin, "ssh"): "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + "\n" +
		"case \"$1\" in *tee*) cat >>" + calls + " ;; *fault-hits*) echo 'files/after-rename kill' ;; esac\n"})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "d03lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), "D03_POINTS=files/after-rename", "BASH_ENV="+noSleep)
	// A watch left running holds the output open past the driver's end.
	cmd.WaitDelay = 5 * time.Second
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("d03lab.sh: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(calls)
	if want := []string{"sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json\n", `"point": "files/after-rename"`, "create -f",
		"pod relay-1 --ignore-not-found -o jsonpath={.spec.nodeName}", "create -f", "fault-hits.log",
		"delete -n voip-ns1 pod/relay-1", "fault-hits.log"}; !labfake.InOrder(string(b), want) {
		t.Errorf("d03lab.sh's steps are not in the order %q:\n%s", want, b)
	}
	if n := strings.Count(string(b), "jsonpath={.spec.nodeName}"); n != looks {
		t.Errorf("d03lab.sh looked %d times for relay-1's node, want %d", n, looks)
	}
	for _, f := range []string{"faults.json", "slices-watch.json", "pods-watch.json", "node-watch.json", "watch-whole", "node-watch-whole", "node-pods.json", "blockquarantines.json",
		"endpointownerships-before.json", "endpointownerships-after.json"} {
		if _, err := os.Stat(filepath.Join(out, f)); (err == nil) == (f == absent) {
			t.Errorf("%s: %v, want only %q missing", f, err, absent)
		}
	}
	for _, f := range []string{"fault-hits.log", "fault-hits-relay-1.log"} {
		if hits, _ := os.ReadFile(filepath.Join(out, f)); string(hits) != "files/after-rename kill\n" {
			t.Errorf("%s = %q, want worker-a's", f, hits)
		}
	}
	if killed, _ := os.ReadFile(filepath.Join(out, "node-killed.log")); string(killed) != "killed\n" {
		t.Errorf("node-killed.log = %q, want the killed container's", killed)
	}
}

// A dry run of D03 installs the fault build with relay-1 held, and gives
// the driver its group's fault points.
func TestLabDryRunD03(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "D03", "unprepare"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	dir := filepath.Join(ev, "D03", "unprepare")
	for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " hold-relay faults blocks=1\n",
		"D03_POINTS=unprepare/after-revoke unprepare/after-cdi-delete unprepare/after-config-delete test/e2e/g3/d03lab.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
}

// D13 runs its machine variants on the lab, with one block on each worker
// and no faults build; new-machine runs on kind only.
func TestLabDryRunD13(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "D13"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for _, v := range []string{"node-kept", "node-deleted", "fast-rejoin", "old-back"} {
		dir := filepath.Join(ev, "D13", v)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " blocks=1\n", "\nD13_VARIANT=" + v + " test/e2e/g3/d13lab.sh " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
	if strings.Contains(out.String(), "new-machine") {
		t.Errorf("dry run printed the kind variant:\n%s", out.String())
	}
}

// D14 runs its five lab variants on the G2 path with relay-1 held and the
// faults build; those with a cut point take two blocks a worker.
// before-grant runs on kind only.
func TestLabDryRunD14(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "D14"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for _, tc := range []struct{ variant, blocks string }{
		{"disk", ""},
		{"memory-after-witness", " blocks=2"},
		{"memory-after-base-read", " blocks=2"},
		{"memory-after-cas", " blocks=2"},
		{"memory-call", ""},
		{"etcd-disk", ""},
		{"etcd-memory-after-witness", ""},
		{"etcd-memory-after-base-read", ""},
		{"etcd-memory-after-cas", ""},
	} {
		driver := "d14lab.sh"
		if strings.HasPrefix(tc.variant, "etcd-") {
			driver = "d14etcdlab.sh"
		}
		dir := filepath.Join(ev, "D14", tc.variant)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 hold-relay faults blocks=1" + tc.blocks + " seed=", "\nD14_VARIANT=" + tc.variant + " test/e2e/g3/" + driver + " " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
	if strings.Contains(out.String(), "before-grant") {
		t.Errorf("dry run printed the kind variant:\n%s", out.String())
	}
}

// L5's rows run on the G2 path with g2path.sh's relays and two blocks on
// each worker, as on kind, so K06's and F06's scratch-1 finds worker-b's
// second block free and M17 a free block on relay-1's node; M17 holds its
// relay without a start deadline. Each variant runs its own driver and
// setting.
func TestLabDryRunL5Rows(t *testing.T) {
	for id, tc := range map[string]struct {
		install  string
		variants [][2]string
	}{
		"K05":  {"g2 relays blocks=2", [][2]string{{"run", "test/e2e/g2/k05.sh"}}},
		"NG08": {"g2 relays blocks=2", [][2]string{{"run", "K05_SET=ng08 test/e2e/g2/k05.sh"}}},
		"K06":  {"g2 relays blocks=2", [][2]string{{"override", "K05_SET=k06 test/e2e/g2/k05.sh"}, {"second-start", "test/e2e/g2/k06.sh"}}},
		// M17 holds relay-m17 Pending: no start deadline.
		"M17":  {"g2 relays hold-relay blocks=2", [][2]string{{"listen", "M17_HOLD=listen test/e2e/g2/m17.sh"}, {"bound", "M17_HOLD=bound test/e2e/g2/m17.sh"}}},
		"F06":  {"g2 relays blocks=2", [][2]string{{"exec", "test/e2e/g2/f06.sh"}, {"second-start", "test/e2e/g2/k06.sh"}}},
		"NG07": {"g2 relays blocks=2", [][2]string{{"run", "test/e2e/g2/ng07.sh"}}},
		"M18": {"g2 relays blocks=2", [][2]string{{"worker", "M18_PART=worker test/e2e/g2/m18.sh"}, {"keys", "M18_PART=keys test/e2e/g2/m18.sh"},
			{"bridge", "M18_PART=bridge test/e2e/g2/m18.sh"}}},
		"NG02": {"g2 relays blocks=2", [][2]string{{"run", "M18_PART=ng02 test/e2e/g2/m18.sh"}}},
		"NG03": {"g2 relays blocks=2", [][2]string{{"run", "M18_PART=ng03 test/e2e/g2/m18.sh"}}},
		// M03 starts both relays itself, on worker-a.
		"M03": {"g2 blocks-on=worker-a blocks=2", [][2]string{{"run", "test/e2e/g2/m03.sh"}}},
		// X04 hands a block over on worker-a and starts its relays itself.
		"X04": {"g2 blocks-on=worker-a media-ports=4 blocks=2", [][2]string{{"main", "X04_VARIANT=main test/e2e/g2/x04lab.sh"},
			{"restart-before-drain", "X04_VARIANT=restart-before-drain test/e2e/g2/x04lab.sh"},
			{"refuse", "X04_VARIANT=refuse test/e2e/g2/x04lab.sh"}, {"stale-sender", "X04_VARIANT=stale-sender test/e2e/g2/x04lab.sh"}}},
	} {
		ev, state := t.TempDir(), t.TempDir()
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", id}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		for _, v := range tc.variants {
			dir := filepath.Join(ev, id, v[0])
			for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " " + tc.install + " seed=7\n", "\n" + v[1] + " " + dir + "\n"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("%s: dry run printed\n%s\nwithout %q", id, out.String(), want)
				}
			}
		}
	}
	// M18's bridge variant needs the lab's bridge.
	args := []string{"-env=kind", "-evidence=" + t.TempDir(), "M18", "bridge"}
	if got := run(t.Context(), args, io.Discard, io.Discard); got != 2 {
		t.Errorf("run(%q) = %d, want 2", args, got)
	}
}

// The gate fault cases run gatefault-lab.sh on the G2 path with the
// relays' faults build and two blocks on each worker, M10 without relays.
// So does M05 with its own driver, and ten UAs in Kamailio's list.
// M17's replaced variant adds the faults build to M17's install, and its
// before-child variant a third block too, for relay-4 beside relay-1 and R.
// M12 runs X04's driver, with both blocks on worker-a.
func TestLabDryRunGateFaults(t *testing.T) {
	for _, tc := range []struct{ id, variant, install, driver string }{
		{"M05", "planned", "g2 relay-faults blocks=2 ten-uas seed=7", "GATEFAULT_VARIANT=planned test/e2e/g2/m05lab.sh"},
		{"M05", "sigterm", "g2 relay-faults blocks=2 ten-uas seed=7", "GATEFAULT_VARIANT=sigterm test/e2e/g2/m05lab.sh"},
		{"M10", "sigterm", "g2 relay-faults blocks=2 seed=7", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=sigterm test/e2e/g2/gatefault-lab.sh"},
		{"M10", "planned", "g2 relay-faults blocks=2 seed=7", "GATEFAULT_CASE=M10 GATEFAULT_VARIANT=planned test/e2e/g2/gatefault-lab.sh"},
		{"M11", "run", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=M11 test/e2e/g2/gatefault-lab.sh"},
		{"M12", "replay", "g2 blocks-on=worker-a media-ports=4 blocks=2 seed=7", "X04_VARIANT=replay test/e2e/g2/x04lab.sh"},
		{"M16", "run", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=M16 test/e2e/g2/gatefault-lab.sh"},
		{"NG05", "run", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=NG05 test/e2e/g2/gatefault-lab.sh"},
		{"NG11", "delete-delay", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=delete-delay test/e2e/g2/gatefault-lab.sh"},
		{"NG11", "early", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=early test/e2e/g2/gatefault-lab.sh"},
		{"NG11", "tombstone", "g2 relays relay-faults blocks=2 seed=7", "GATEFAULT_CASE=NG11 GATEFAULT_VARIANT=tombstone test/e2e/g2/gatefault-lab.sh"},
		{"M17", "replaced", "g2 relays hold-relay blocks=2 relay-faults seed=7", "GATEFAULT_CASE=M17 test/e2e/g2/gatefault-lab.sh"},
		{"M17", "before-child", "g2 relays hold-relay blocks=2 relay-faults blocks=3 seed=7",
			"GATEFAULT_CASE=M17 GATEFAULT_VARIANT=before-child test/e2e/g2/gatefault-lab.sh"},
	} {
		ev, state := t.TempDir(), t.TempDir()
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", tc.id, tc.variant}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		dir := filepath.Join(ev, tc.id, tc.variant)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " " + tc.install + "\n", "\n" + tc.driver + " " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s %s: dry run printed\n%s\nwithout %q", tc.id, tc.variant, out.String(), want)
			}
		}
	}
	// replaced needs the lab's faults build.
	args := []string{"-env=kind", "-evidence=" + t.TempDir(), "M17", "replaced"}
	if got := run(t.Context(), args, io.Discard, io.Discard); got != 2 {
		t.Errorf("run(%q) = %d, want 2", args, got)
	}
}

// A file of x03lab.sh's cluster_state has its name only when each kubectl
// that writes it succeeded, one that printed half of its answer not.
func TestX03LabFilesWhole(t *testing.T) {
	t.Parallel()
	all := []string{"blockquarantines", "controller", "controlterms", "executor", "kamailio-candidates", "kamailio-sets", "leases", "ledgers", "relayepochs", "relays",
		"resourceclaims", "resourceslices", "setauthorities"}
	for name, tc := range map[string]struct {
		kubectl string
		cut     []string
	}{
		"every kubectl fails":           {"echo half; exit 1", all},
		"only Kamailio's sets fail":     {`echo half; case "$*" in *rtpengine.show*) exit 1 ;; esac`, []string{"kamailio-sets"}},
		"only its candidates fail":      {`echo half; case "$*" in *htable.dump*) exit 1 ;; esac`, []string{"kamailio-candidates"}},
		"every kubectl answers in full": {"echo whole", nil},
	} {
		env, _ := labfake.Lab(t, tc.kubectl)
		out := t.TempDir()
		// Under || no failure ends cluster_state before its last file.
		cmd := exec.Command("bash", "-c", `. "$1" "$2"; cluster_state before || true`, "x03lab",
			filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "x03lab.sh"), out)
		cmd.Env = append(os.Environ(), append(env, "X03_VARIANT=sigterm")...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
		var got []string
		for _, f := range all {
			ext := map[string]string{"executor": ".log", "kamailio-candidates": ".txt", "kamailio-sets": ".txt"}[f]
			if _, err := os.Stat(filepath.Join(out, f+"-before"+cmp.Or(ext, ".json"))); errors.Is(err, fs.ErrNotExist) {
				got = append(got, f)
			}
		}
		if !slices.Equal(got, tc.cut) {
			t.Errorf("%s: no file of %q, want none of %q", name, got, tc.cut)
		}
	}
}

// The SIP cases run sipcaselab.sh on the G2 path without relays, as the
// driver starts relay-1 alone. Two of M14's variants need its faults build,
// and M09 codec changes on.
func TestLabDryRunSIP(t *testing.T) {
	for _, tc := range []struct{ id, variant, install string }{
		{"M06", "m06-long", "blocks=2"},
		{"M06", "m06-hold", "blocks=2 hash-table-tout=300"},
		{"M08", "m08", "blocks=2"},
		{"M09", "m09-change", "blocks=2 codec-change"},
		{"M09", "m09-refused", "blocks=2 codec-change"},
		{"M09", "m09-restart", "blocks=2 codec-change"},
		{"M09-MVP", "m09", "blocks=2"},
		{"M13", "m13-refuse", "blocks=2"},
		{"M14", "m14-retransmit", "blocks=2 relay-faults"},
		{"M14", "m14-cancel-in-offer", "blocks=2 relay-faults"},
		{"M14", "m14-crossing-cancel-first", "blocks=2"},
		{"M14", "m14-crossing-200-first", "blocks=2"},
		{"M14", "m14-reinvite-cancel", "blocks=2"},
		{"M19", "m19-refuse", "blocks=2 rollback"},
		{"M19", "m19-mixed", "blocks=2 rollback"},
		{"NG13", "ng13-refused", "blocks=2"},
		{"NG14", "m13-refuse", "blocks=2"},
		{"NG14", "ng14-cancel", "blocks=2"},
		{"NG15", "ng15-untracked", "blocks=2 rollback untracked"},
		{"NG15", "ng15-node", "blocks=2 rollback"},
		{"NG15", "ng15-controller", "blocks=2 rollback"},
		{"NG15", "ng15-pod", "blocks=2 rollback"},
		{"NG15", "ng15-kamailio", "blocks=2 rollback"},
		{"NG15", "ng15-kamailio-lost", "blocks=2 rollback"},
		{"NG15", "ng15-resend", "blocks=2 rollback"},
		{"NG15", "ng15-late", "blocks=2 rollback relay-faults"},
		{"NG15", "ng15-race", "blocks=2 rollback relay-faults"},
		{"NG15", "ng15-past-drain", "blocks=2 rollback relay-faults"},
		{"NG15", "ng15-rtpengine", "blocks=2 rollback"},
		{"NG15", "ng15-gate", "blocks=2 rollback"},
	} {
		_, name, _ := strings.Cut(tc.variant, "-")
		name = cmp.Or(name, "run")
		ev := t.TempDir()
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + t.TempDir(), "-dry-run", "-seed=7", tc.id, name}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		dir := filepath.Join(ev, tc.id, name)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 " + tc.install + " seed=7\n", "\nSIPCASE_VARIANT=" + tc.variant + " test/e2e/g2/sipcaselab.sh " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: dry run printed\n%s\nwithout %q", tc.variant, out.String(), want)
			}
		}
	}
}

// X03 runs on the lab on the G2 path, one block on each worker, with its
// lab driver for each variant.
func TestLabDryRunX03(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "X03"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for _, v := range []string{"sigterm", "sigkill"} {
		dir := filepath.Join(ev, "X03", v)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 blocks=1 seed=7\n",
			"X03_VARIANT=" + v + " test/e2e/g3/x03lab.sh " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// D08 runs on the lab on the G2 path, one block on each worker, with its
// lab driver.
func TestLabDryRunD08(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "D08"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	dir := filepath.Join(ev, "D08", "node-pod-deleted")
	for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 blocks=2 seed=7\n", "test/e2e/g3/d08lab.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
	dir = filepath.Join(ev, "D08", "node-rolled-back")
	for _, want := range []string{" base-node seed=7\n", "\nD08_VARIANT=node-rolled-back test/e2e/g3/d08lab.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
}

// D09-P2 runs on the G2 path with node.handover.
func TestLabDryRunD09P2(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "D09-P2"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	dir := filepath.Join(ev, "D09-P2", "works")
	for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 blocks=1 handover seed=7\n", "test/e2e/g3/d09p2lab.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
}

// F02 and F03 run each variant on the lab as on kind, with f02lab.sh and
// one block on each worker.
func TestLabDryRunF02(t *testing.T) {
	for id, variants := range map[string][]string{"F02": {"cut", "force-delete", "node-deleted", "out-of-service"}, "F03": {"pod", "claim"}} {
		ev, state := t.TempDir(), t.TempDir()
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", id}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		for _, v := range variants {
			dir := filepath.Join(ev, id, v)
			for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " blocks=1\n", "\nF02_VARIANT=" + v + " test/e2e/g3/f02lab.sh " + dir + "\n"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("%s: dry run printed\n%s\nwithout %q", id, out.String(), want)
				}
			}
		}
	}
}

// F04 runs cooling on the lab on the G2 path, one block on each worker,
// with its lab driver.
func TestLabDryRunF04(t *testing.T) {
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "F04"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	// A late variant has four media ports to a block, so that the second call
	// gets the first one's.
	for _, v := range []struct{ name, install, driver string }{
		{"cooling", "", "\ntest/e2e/g3/f04lab.sh "},
		{"cooling-heuristic", " no-strict-source", "\nF04_MEDIA=heuristic test/e2e/g3/f04lab.sh "},
		{"cooling-delayed", " no-strict-source learning-delayed", "\nF04_MEDIA=delayed test/e2e/g3/f04lab.sh "},
		{"late", " media-ports=4", "\ntest/e2e/g3/f04late.sh "},
		{"late-heuristic", " media-ports=4 no-strict-source", "\nF04_MEDIA=heuristic test/e2e/g3/f04late.sh "},
		{"late-delayed", " media-ports=4 no-strict-source learning-delayed", "\nF04_MEDIA=delayed test/e2e/g3/f04late.sh "},
	} {
		dir := filepath.Join(ev, "F04", v.name)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 blocks=1" + v.install + " seed=7\n", v.driver + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// Both variants of UPGRADE install the older build, strict-source without
// the flag that its upgrades turn on.
func TestLabDryRunUpgrade(t *testing.T) {
	ev := t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + t.TempDir(), "-dry-run", "-seed=7", "UPGRADE"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for _, v := range []struct{ name, install, driver string }{
		{"run", "base", "\ntest/e2e/g3/upgradelab.sh "},
		{"strict-source", "base no-strict-source", "\nUPGRADE_STRICT=1 test/e2e/g3/upgradelab.sh "},
	} {
		dir := filepath.Join(ev, "UPGRADE", v.name)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 blocks=2 " + v.install + " seed=7\n", v.driver + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// B01 runs both arms with B02's driver and installs the baseline builds for
// the arm baseline only.
func TestLabDryRunB01(t *testing.T) {
	ev := t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + t.TempDir(), "-dry-run", "-seed=7", "B01"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for arm, install := range map[string]string{"dra": "", "baseline": " baseline"} {
		dir := filepath.Join(ev, "B01", arm)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 relays media-ports=256 blocks=2" + install + " seed=7\n", "\nB01_ARM=" + arm + " test/e2e/g3/b02lab.sh " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// B03 starts with two relays of ours and KubeVoIP in the mode of the
// variant.
func TestLabDryRunB03(t *testing.T) {
	ev := t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + t.TempDir(), "-dry-run", "-seed=7", "B03"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for mode, install := range map[string]string{"service": "kubevoip", "hostnetwork": "kubevoip=hostnetwork"} {
		dir := filepath.Join(ev, "B03", mode)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 relays media-ports=256 blocks=2 " + install + " seed=7\n", "\nB03_MODE=" + mode + " test/e2e/g3/b03lab.sh " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// B02 has two blocks of 256 media ports on each worker. Its variant dra
// starts with two relays, and the others with KubeVoIP and its driver.
func TestLabDryRunB02(t *testing.T) {
	ev := t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + t.TempDir(), "-dry-run", "-seed=7", "B02"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	for arm, tc := range map[string]struct{ install, driver string }{
		"dra":               {"relays", "test/e2e/g3/b02lab.sh"},
		"kubevoip-widen":    {"kubevoip", "B02_ARM=kubevoip-widen test/e2e/g3/b02kvlab.sh"},
		"kubevoip-replicas": {"kubevoip", "B02_ARM=kubevoip-replicas test/e2e/g3/b02kvlab.sh"},
	} {
		dir := filepath.Join(ev, "B02", arm)
		for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 media-ports=256 blocks=2 " + tc.install + " seed=7\n", "\n" + tc.driver + " " + dir + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
			}
		}
	}
}

// A case that differs on the lab runs its lab variants with its lab
// install, and all of them unless named.
func TestLabDryRunLabCase(t *testing.T) {
	cases = append(cases, g3.Case{ID: "T97", Driver: "k.sh", LabDriver: "l.sh", Variants: []g3.Variant{{Name: "kind-only"}},
		Lab: &g3.Case{Variants: []g3.Variant{{Name: "lab-one"}}, Faults: true, Blocks: 2, G2: true}})
	t.Cleanup(func() { cases = cases[:len(cases)-1] })
	ev, state := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", "-seed=7", "T97"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	dir := filepath.Join(ev, "T97", "lab-one")
	for _, want := range []string{"hack/lab/g3.sh install /stage " + dir + " g2 faults blocks=2 seed=7\n", "l.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
	if strings.Contains(out.String(), "kind-only") {
		t.Errorf("dry run printed the kind variant:\n%s", out.String())
	}
	// lab-one is not a variant on kind: a usage error, before anything runs.
	args = []string{"-env=kind", "-evidence=" + ev, "T97", "lab-one"}
	if got := run(t.Context(), args, &out, io.Discard); got != 2 {
		t.Errorf("run(%q) = %d, want 2", args, got)
	}
}

// After a cancel in the first of two variants, only that one, which holds
// the lab, is recorded: the second has no lab of its own.
func TestLabCanceledRecordsHolder(t *testing.T) {
	root, state, dir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	calls := filepath.Join(state, "calls")
	if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n",
		filepath.Join(root, "driver.sh"):                 "#!/bin/sh\n",
	})
	g3.Judges["T96"] = func(string) ([]g1.Observation, error) { return nil, nil }
	t.Cleanup(func() { delete(g3.Judges, "T96") })
	l := &labRun{root: root, state: state, stage: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	setup := func(ctx context.Context, r *g1.VariantRun, dir string) error {
		defer cancel()
		return l.setup(ctx, r, dir)
	}
	rn := &g3.Runner{Root: root, Head: "c0ffee", Setup: setup, Look: l.look, Files: l.files}
	c := g3.Case{ID: "T96", Driver: "driver.sh", Variants: []g3.Variant{{Name: "one"}, {Name: "two"}}}
	a := g1.Attempt{CaseID: "T96", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "lab"}
	_, _ = rn.Run(ctx, c, a, 5, dir)
	if b, _ := os.ReadFile(calls); strings.Count(string(b), "g3 record") != 1 {
		t.Errorf("steps\n%s\nwant one g3 record, of the variant that held the lab", b)
	}
}

// The end after a cancel stops on another SIGTERM, or at endLimit.
func TestLabEndStops(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit time.Duration
		term  bool
	}{{"sigterm", time.Minute, true}, {"limit", time.Second, false}} {
		t.Run(tc.name, func(t *testing.T) {
			state, dir := t.TempDir(), t.TempDir()
			started := filepath.Join(state, "started")
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\ntouch " + started + "\nexec sleep 60\n",
			})
			old := endLimit
			endLimit = tc.limit
			t.Cleanup(func() { endLimit = old })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if tc.term {
				go func() {
					if _, ok := kind.WaitFor(30*time.Second, func() bool { _, err := os.Stat(started); return err == nil }); ok {
						_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
					}
				}()
			}
			begin := time.Now()
			if err := (&labRun{state: state}).end(ctx, dir); err == nil || time.Since(begin) > 30*time.Second {
				t.Errorf("end = %v after %v, want an error well before the fake labctl's 60 s", err, time.Since(begin))
			}
		})
	}
}

// A SIGTERM during g3.sh record stops the record, is not raised again, and
// leaves the revert and the check of the end alone.
func TestLabTermInRecord(t *testing.T) {
	root, state, dir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	calls, started := filepath.Join(state, "calls"), filepath.Join(state, "started")
	if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\nsleep 0.2\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\n[ \"$1\" = record ] || exit 0\ntouch " + started + "\nexec sleep 60\n",
	})
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM)
	defer signal.Stop(sig)
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()
	l := &labRun{root: root, state: state, stage: t.TempDir()}
	if err := l.setup(ctx, &g1.VariantRun{}, dir); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(calls)
	go func() {
		if _, ok := kind.WaitFor(30*time.Second, func() bool { _, err := os.Stat(started); return err == nil }); ok {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
	}()
	begin := time.Now()
	if err := l.look(ctx, &g1.VariantRun{}, dir); err == nil || time.Since(begin) > 40*time.Second {
		t.Errorf("look = %v after %v, want an error before the record's 60 s", err, time.Since(begin))
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Error("the SIGTERM did not cancel the run")
	}
	if err := l.end(ctx, dir); err != nil {
		t.Errorf("end after the SIGTERM: %v", err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "revert\ncheck\n" {
		t.Errorf("labctl ran %q, want revert and check", b)
	}
	if n := len(sig); n != 1 {
		t.Errorf("got SIGTERM %d times, want 1", n)
	}
}

// A SIGTERM during setup's revert stops that revert, is not raised again,
// and leaves the revert and the check of the end alone.
func TestLabTermInRevert(t *testing.T) {
	state, dir := fakeLab(t, ""), t.TempDir()
	calls, started := filepath.Join(state, "calls"), filepath.Join(state, "started")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\n[ -e " + started + " ] || { touch " + started + "; exec sleep 60; }\n" +
			"sleep 0.2\necho \"$1\" >>" + calls + "\n",
	})
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM)
	defer signal.Stop(sig)
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()
	go func() {
		if _, ok := kind.WaitFor(30*time.Second, func() bool { _, err := os.Stat(started); return err == nil }); ok {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
	}()
	l := &labRun{state: state}
	begin := time.Now()
	if err := l.setup(ctx, &g1.VariantRun{}, dir); err == nil || ctx.Err() == nil || time.Since(begin) > 40*time.Second {
		t.Errorf("setup = %v after %v, context %v; want both ended by the SIGTERM before the revert's 60 s", err, time.Since(begin), ctx.Err())
	}
	if err := l.end(ctx, dir); err != nil {
		t.Errorf("end after the SIGTERM: %v", err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "revert\ncheck\n" {
		t.Errorf("labctl ran %q, want revert and check", b)
	}
	if n := len(sig); n != 1 {
		t.Errorf("got SIGTERM %d times, want 1", n)
	}
}

// A canceled labctl gets TERM, so that its own handler undoes what it
// started.
func TestLabctlCanceled(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	started, termed := filepath.Join(state, "started"), filepath.Join(state, "termed")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\ntrap 'touch " + termed + "; exit 1' TERM\ntouch " + started + "\nsleep 60 &\nwait\n",
	})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		kind.WaitFor(30*time.Second, func() bool { _, err := os.Stat(started); return err == nil })
		cancel()
	}()
	if err := (&labRun{state: state}).labctl(ctx, "revert", filepath.Join(dir, "revert.txt")); err == nil {
		t.Error("a canceled labctl revert returned no error")
	}
	if _, err := os.Stat(termed); err != nil {
		t.Errorf("labctl got no TERM when its run was canceled: %v", err)
	}
}

// A relative -lab-state, -stage or -evidence names a directory from where
// run starts, though g3.sh and the drivers run in the repository.
func TestLabRelativeState(t *testing.T) {
	// run needs the repository around it, for its commit.
	t.Chdir("..")
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"-env=lab", "-evidence=ev", "-stage=st", "-lab-state=state", "-dry-run", "T01"}
	if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	dir := filepath.Join(here, "ev", "T01", "relay-ready")
	for _, want := range []string{filepath.Join(here, "state", "bin", "current", "labctl") + " revert -state " + filepath.Join(here, "state") + "\n",
		"hack/lab/g3.sh install " + filepath.Join(here, "st") + " " + dir + " ", "test/e2e/g3/t01.sh " + dir + "\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run printed\n%s\nwithout %q", out.String(), want)
		}
	}
}

// A formal attempt needs a checkout without changes, the stage's records
// of its HEAD, the executor's too on the G2 path and the baseline builds'
// too when a variant installs them, and g3.sh preflight to pass.
func TestLabFormalPreflight(t *testing.T) {
	root, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	git := func(args ...string) string {
		t.Helper()
		b, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\necho \"g3 $*\" >>" + calls + "\nexit $G3_RC\n"})
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "t")
	head := git("rev-parse", "HEAD")
	rec := `{"upstream": {"commit": "` + head + `"}}`
	baseline := g3.Case{Variants: []g3.Variant{{Name: "dra"}, {Name: "baseline", Install: []string{"baseline"}}}}
	builds := append(slices.Clone(g1.StageImages), "images-baseline/dra-voip-node.buildinfo", "images-baseline/voip-controller.buildinfo", "images-baseline/voip-relay.buildinfo")
	for _, tc := range []struct {
		name    string
		c       g3.Case
		records []string
		g3RC    string
		dirty   bool
		ok      bool
	}{
		{"clean", g3.Case{}, g1.StageImages, "0", false, true},
		{"G2", g3.Case{G2: true}, append(slices.Clone(g1.StageImages), "voip-kamailio-executor.json"), "0", false, true},
		{"G2 without the executor's record", g3.Case{G2: true}, g1.StageImages, "0", false, false},
		{"a G2 variant without the executor's record", g3.Case{Variants: []g3.Variant{{Name: "one"}, {Name: "two", Install: []string{"g2"}}}}, g1.StageImages, "0", false, false},
		{"no relay record", g3.Case{}, g1.StageImages[:2], "0", false, false},
		{"baseline", baseline, builds, "0", false, true},
		{"baseline without its relay's build", baseline, builds[:len(builds)-1], "0", false, false},
		{"a changed checkout", g3.Case{}, g1.StageImages, "0", true, false},
		{"a host not quiet", g3.Case{}, g1.StageImages, "1", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := t.TempDir()
			files := map[string]string{filepath.Join(stage, "dra-voip-node-faults.buildinfo"): "\tbuild\t-tags=dravoip_faults\n\tbuild\tvcs.revision=" + head + "\n\tbuild\tvcs.modified=false\n"}
			for _, n := range tc.records {
				if strings.HasSuffix(n, ".json") {
					files[filepath.Join(stage, n)] = rec
				} else if strings.HasPrefix(n, "images-baseline/") {
					files[filepath.Join(stage, n)] = "\tbuild\t-tags=dravoip_baseline\n\tbuild\tvcs.revision=" + head + "\n\tbuild\tvcs.modified=false\n"
				}
			}
			labfake.WriteFiles(t, files)
			if tc.dirty {
				labfake.WriteFiles(t, map[string]string{filepath.Join(root, "hack", "lab", "g3.sh"): "#!/bin/sh\nexit 0\n"})
				t.Cleanup(func() { git("checkout", "-q", ".") })
			}
			t.Setenv("G3_RC", tc.g3RC)
			_ = os.Remove(calls)
			err := (&labRun{root: root, stage: stage}).preflight(t.Context(), tc.c)
			if (err == nil) != tc.ok {
				t.Errorf("preflight: %v, want passing %v", err, tc.ok)
			}
			if b, _ := os.ReadFile(calls); tc.ok && string(b) != "g3 preflight "+stage+"\n" {
				t.Errorf("g3.sh ran %q, want preflight of the stage", b)
			}
		})
	}
}

// run refuses a formal lab attempt, or a check with -preflight, that
// preflight refuses before it writes anything.
func TestLabFormalRefused(t *testing.T) {
	for _, flag := range []string{"-purpose=formal", "-preflight"} {
		ev, state := t.TempDir(), t.TempDir()
		// A lab with a build, so that only preflight stops the attempt.
		labfake.WriteFiles(t, map[string]string{filepath.Join(state, "current"): "b1\n"})
		var stderr bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=" + t.TempDir(), "-lab-state=" + state, flag, "T01"}
		if got := run(t.Context(), args, io.Discard, &stderr); got != 1 || !strings.Contains(stderr.String(), "a formal attempt needs:") {
			t.Errorf("run(%q) = %d, want 1 and what a formal attempt needs\n%s", args, got, stderr.String())
		}
		if entries, _ := os.ReadDir(ev); len(entries) != 0 {
			t.Errorf("run(%q) left %d entries in the evidence directory, want none", args, len(entries))
		}
	}
}

func TestPreflightOnKind(t *testing.T) {
	var stderr bytes.Buffer
	args := []string{"-env=kind", "-evidence=" + t.TempDir(), "-preflight", "D12"}
	if got := run(t.Context(), args, io.Discard, &stderr); got != 2 || !strings.Contains(stderr.String(), "-preflight is for the lab") {
		t.Errorf("run(%q) = %d, %q; want 2 and the reason", args, got, stderr.String())
	}
}

// A formal attempt, and a check with -preflight, checks the host with
// g3.sh preflight before each variant's install, as its dry run prints.
func TestLabDryRunFormal(t *testing.T) {
	for _, flag := range []string{"-purpose=formal", "-preflight"} {
		ev, state := t.TempDir(), t.TempDir()
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=/stage", "-lab-state=" + state, "-dry-run", flag, "-seed=7", "T01"}
		if got := run(t.Context(), args, &out, os.Stderr); got != 0 {
			t.Fatalf("run(%q) = %d, want 0", args, got)
		}
		dir := filepath.Join(ev, "T01", "relay-ready")
		if want := []string{"mark needs-revert\nhack/lab/g3.sh preflight /stage\nhack/lab/g3.sh install /stage " + dir + " "}; !labfake.InOrder(out.String(), want) {
			t.Errorf("run(%q) printed\n%s\nwithout %q", args, out.String(), want)
		}
	}
}

// Before each variant of a formal attempt, setup checks the host again
// with g3.sh preflight and installs only when it passes.
func TestLabSetupFormal(t *testing.T) {
	for _, rc := range []string{"0", "1"} {
		root, state := t.TempDir(), t.TempDir()
		t.Setenv("HOME", t.TempDir())
		calls := filepath.Join(state, "calls")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
			filepath.Join(state, "current"):                  "b1\n",
			filepath.Join(state, "builds", "b1", "x"):        "",
			filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n[ \"$1\" != preflight ] || exit " + rc + "\n",
		})
		l := &labRun{root: root, state: state, stage: t.TempDir(), needsPreflight: true}
		err := l.setup(t.Context(), &g1.VariantRun{}, t.TempDir())
		l.unlock()
		want := "revert\ng3 preflight\ng3 install\n"
		if rc != "0" {
			want = "revert\ng3 preflight\n"
		}
		if b, _ := os.ReadFile(calls); string(b) != want || (err == nil) != (rc == "0") {
			t.Errorf("setup with preflight exiting %s: %v, steps\n%s\nwant\n%s", rc, err, b, want)
		}
	}
}

// setup and end release a lock that an earlier variant still holds, as
// one that ended before Look does, so that labctl's revert can take it.
func TestLabRevertUnlocks(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	calls := filepath.Join(state, "calls")
	if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\nflock -n \"$HOME/" + labctl.LockName + "\" echo \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n",
	})
	l := &labRun{root: root, state: state, stage: t.TempDir()}
	defer l.unlock()
	for range 2 {
		if err := l.setup(t.Context(), &g1.VariantRun{}, t.TempDir()); err != nil {
			t.Fatalf("setup with the lock held: %v", err)
		}
	}
	if err := l.end(t.Context(), t.TempDir()); err != nil {
		t.Fatalf("end with the lock held: %v", err)
	}
	if b, _ := os.ReadFile(calls); string(b) != "revert\ng3 install\nrevert\ng3 install\nrevert\ncheck\n" {
		t.Errorf("steps\n%s\nwant two reverts and installs, then the end's revert and check", b)
	}
}

// setup refuses a lab another holds before it marks the lab, and fails
// when it cannot write the mark.
func TestLabSetupRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, state string)
	}{
		{"locked", func(t *testing.T, state string) {
			f, err := labctl.Lock("other", state)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
		}},
		{"mark not writable", func(t *testing.T, state string) {
			if err := os.Chmod(filepath.Join(state, "builds", "b1"), 0o555); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state := t.TempDir(), t.TempDir()
			t.Setenv("HOME", t.TempDir())
			calls := filepath.Join(state, "calls")
			if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
				t.Fatal(err)
			}
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
				filepath.Join(state, "current"):                  "b1\n",
				filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n",
			})
			tc.prep(t, state)
			l := &labRun{root: root, state: state, stage: t.TempDir()}
			defer l.unlock()
			if err := l.setup(t.Context(), &g1.VariantRun{}, t.TempDir()); err == nil {
				t.Error("setup = nil error, want one")
			}
			if _, err := os.Stat(filepath.Join(state, "builds", "b1", "needs-revert")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("needs-revert after a refused setup: %v, want none", err)
			}
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), "g3 install") {
				t.Errorf("steps\n%s\nwant no install", b)
			}
		})
	}
}

// With keepFailed only the lab of an attempt that failed, was not canceled
// and installed something stays: marked, unlocked and with the command that
// reverts it. The next attempt is refused until the mark is gone.
func TestLabKeepFailed(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		keep, installed, failed, cancel bool
		kept                            bool
	}{
		{"failed", true, true, true, false, true},
		{"pass", true, true, false, false, false},
		{"canceled", true, true, true, true, false},
		{"nothing installed", true, false, true, false, false},
		{"no option", false, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, dir := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", t.TempDir())
			calls, mark := filepath.Join(state, "calls"), filepath.Join(state, "builds", "b1", "needs-revert")
			if err := os.MkdirAll(filepath.Dir(mark), 0o755); err != nil {
				t.Fatal(err)
			}
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\nrm -f " + mark + "\n",
				filepath.Join(state, "current"):                  "b1\n",
				filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\n",
			})
			l := &labRun{root: root, state: state, stage: t.TempDir(), keepFailed: tc.keep}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.installed {
				if err := l.setup(ctx, &g1.VariantRun{}, dir); err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(calls)
			}
			if tc.cancel {
				cancel()
			}
			var out bytes.Buffer
			if err := l.finish(ctx, &out, dir, tc.failed); err != nil {
				t.Fatal(err)
			}
			want, revert := "revert\ncheck\n", filepath.Join(state, "bin", "current", "labctl")+" revert -state "+state
			if tc.kept {
				want = ""
			}
			if b, _ := os.ReadFile(calls); string(b) != want {
				t.Errorf("labctl ran %q, want %q", b, want)
			}
			if got := strings.Contains(out.String(), revert); got != tc.kept {
				t.Errorf("printed %q, with the revert command %v, want %v", out.String(), got, tc.kept)
			}
			if lock, err := labctl.Lock("next", state); err != nil {
				t.Errorf("the lab lock is held after the attempt: %v", err)
			} else {
				_ = lock.Close()
			}
			// The runner needs its own repository here, for the commit.
			var stderr bytes.Buffer
			ev := t.TempDir()
			args := []string{"-env=lab", "-evidence=" + ev, "-stage=" + t.TempDir(), "-lab-state=" + state, "-purpose=formal", "T01"}
			if got := run(t.Context(), args, io.Discard, &stderr); got != 1 || strings.Contains(stderr.String(), revert) != tc.kept {
				t.Errorf("the next attempt: exit %d, %q; want 1, for the kept lab %v", got, stderr.String(), tc.kept)
			}
			if entries, _ := os.ReadDir(ev); len(entries) != 0 {
				t.Errorf("the refused attempt left %d entries in the evidence directory", len(entries))
			}
		})
	}
}

// fakeLab makes a lab with build b1, whose labctl and F03 driver write
// what ran to calls, and changes to a repository with the driver, which
// also runs the shell command driver, and a g3.sh that runs the script
// g3-STEP of the state, if any. It returns the lab's state.
func fakeLab(t *testing.T, driver string) string {
	t.Helper()
	root, state := t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Chdir(root)
	calls := filepath.Join(state, "calls")
	if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"):      "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                       "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):           "#!/bin/sh\n[ ! -e " + state + "/g3-$1 ] || . " + state + "/g3-$1\n",
		filepath.Join(root, "test", "e2e", "g3", "f02lab.sh"): "#!/bin/sh\necho driver >>" + calls + "\n" + driver + "\n",
	})
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "t"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	return state
}

// A check with -keep-failed ends after its first variant, INVALID here as
// g3.sh records nothing, and the next one leaves the kept lab alone.
func TestLabKeepFailedRun(t *testing.T) {
	state, ev := fakeLab(t, ""), t.TempDir()
	calls := filepath.Join(state, "calls")
	for _, want := range []string{"the lab is kept, not reverted", "the lab is kept by -keep-failed: " + filepath.Join(ev, "F03")} {
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + ev, "-stage=" + t.TempDir(), "-lab-state=" + state, "-keep-failed", "F03"}
		if got := run(t.Context(), args, &out, &out); got != 1 || !strings.Contains(out.String(), want) {
			t.Errorf("run(%q) = %d, want 1 and %q\n%s", args, got, want, out.String())
		}
		if b, _ := os.ReadFile(calls); string(b) != "revert\ndriver\n" {
			t.Errorf("ran %q, want one revert and one driver", b)
		}
	}
}

// The lab is reverted when the runner itself fails, here as the driver
// took its run.json, and when the lab cannot be kept, here as its mark is
// gone.
func TestLabKeepFailedReverts(t *testing.T) {
	for name, driver := range map[string]string{"runner error": `mkdir "$1/run.json"`, "no mark": `rm "$LAB_STATE/builds/b1/needs-revert"`} {
		t.Run(name, func(t *testing.T) {
			state, ev := fakeLab(t, driver), t.TempDir()
			var out bytes.Buffer
			args := []string{"-env=lab", "-evidence=" + ev, "-stage=" + t.TempDir(), "-lab-state=" + state, "-keep-failed", "F03"}
			if got := run(t.Context(), args, &out, &out); got != 1 || strings.Contains(out.String(), "the lab is kept") {
				t.Errorf("run(%q) = %d, want 1 and a lab that is not kept\n%s", args, got, out.String())
			}
			if b, _ := os.ReadFile(filepath.Join(state, "calls")); string(b) != "revert\ndriver\nrevert\ncheck\n" {
				t.Errorf("ran %q, want a revert and a check after the driver", b)
			}
		})
	}
}

// When the revert before a later variant fails, the lab has no install of
// that variant and is reverted.
func TestLabKeepFailedRevertFails(t *testing.T) {
	state, dir := fakeLab(t, ""), t.TempDir()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	l := &labRun{root: root, state: state, stage: t.TempDir(), keepFailed: true}
	if err := l.setup(t.Context(), &g1.VariantRun{}, dir); err != nil {
		t.Fatal(err)
	}
	labctlFile := filepath.Join(state, "bin", "current", "labctl")
	labfake.WriteFiles(t, map[string]string{labctlFile: "#!/bin/sh\nexit 1\n"})
	if err := l.setup(t.Context(), &g1.VariantRun{}, dir); err == nil {
		t.Fatal("setup passed with a failed revert")
	}
	labfake.WriteFiles(t, map[string]string{labctlFile: "#!/bin/sh\necho \"$1\" >>" + filepath.Join(state, "calls") + "\n"})
	_ = os.Remove(filepath.Join(state, "calls"))
	if err := l.finish(t.Context(), io.Discard, dir, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "calls")); string(b) != "revert\ncheck\n" {
		t.Errorf("labctl ran %q, want revert and check", b)
	}
}

// Only a mark that keep wrote refuses an attempt. The one a killed run
// left, and one that cannot be read, do not.
func TestLabKept(t *testing.T) {
	state := fakeLab(t, "")
	l := &labRun{state: state}
	for reason, want := range map[string]bool{"the G3 runner installs dra-voip for x": false, keptReason + "x": true} {
		if err := labctl.MarkNeedsRevert(state, "b1", labctl.NeedsRevert{Schema: 1, RunID: "g3-x", Reason: reason, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := l.kept(); (err != nil) != want {
			t.Errorf("kept() with the mark %q = %v, want an error %v", reason, err, want)
		}
		// A dry run touches no lab, so it prints its steps for a kept one too.
		var out bytes.Buffer
		args := []string{"-env=lab", "-evidence=" + t.TempDir(), "-stage=/stage", "-lab-state=" + state, "-dry-run", "F03"}
		if got := run(t.Context(), args, &out, &out); got != 0 || !strings.Contains(out.String(), "hack/lab/g3.sh install /stage") {
			t.Errorf("run(%q) with the mark %q = %d, want 0 and the steps\n%s", args, reason, got, out.String())
		}
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(state, "builds", "b1", "needs-revert"): "x"})
	if err := l.kept(); err != nil {
		t.Errorf("kept() with a mark that cannot be read = %v, want nil", err)
	}
}

// A lab that another attempt kept after this one began is not reverted:
// not after the preflight, when the attempt ends without a plan, nor by
// setup or end.
func TestLabKeptSince(t *testing.T) {
	state, stage, ev := fakeLab(t, ""), t.TempDir(), t.TempDir()
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	mark := labctl.NeedsRevert{Schema: 1, RunID: "g3-x", Reason: keptReason + "x", At: time.Now()}
	b, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(state, "mark"):         string(b),
		filepath.Join(state, "g3-preflight"): "cp " + state + "/mark " + state + "/builds/b1/needs-revert\n",
		filepath.Join(stage, "dra-voip-node-faults.buildinfo"): "\tbuild\t-tags=dravoip_faults\n\tbuild\tvcs.revision=" +
			strings.TrimSpace(string(head)) + "\n\tbuild\tvcs.modified=false\n",
	}
	for _, n := range g1.StageImages {
		if strings.HasSuffix(n, ".json") {
			files[filepath.Join(stage, n)] = `{"upstream": {"commit": "` + strings.TrimSpace(string(head)) + `"}}`
		}
	}
	labfake.WriteFiles(t, files)
	l := &labRun{state: state, stage: stage}
	var stderr bytes.Buffer
	args := []string{"-env=lab", "-evidence=" + ev, "-stage=" + stage, "-lab-state=" + state, "-purpose=formal", "F03"}
	if got := run(t.Context(), args, io.Discard, &stderr); got != 1 || !strings.Contains(stderr.String(), l.revertCmd()) {
		t.Errorf("run(%q) = %d, %q; want 1 and the revert command", args, got, stderr.String())
	}
	if entries, _ := os.ReadDir(ev); len(entries) != 0 {
		t.Errorf("the refused attempt left %d entries in the evidence directory", len(entries))
	}
	for name, err := range map[string]error{"setup": l.setup(t.Context(), &g1.VariantRun{}, ev), "end": l.end(t.Context(), ev)} {
		if err == nil || !strings.Contains(err.Error(), l.revertCmd()) {
			t.Errorf("%s on a kept lab = %v, want the revert command", name, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(state, "calls")); len(b) != 0 {
		t.Errorf("labctl ran %q on a kept lab", b)
	}
}

// A lab that was reverted before keep got the lock is not marked as kept.
func TestLabKeepReverted(t *testing.T) {
	state := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(state, "builds", "b1"), 0o755); err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(state, "current"): "b1\n"})
	if err := (&labRun{state: state}).keep(io.Discard, "dir"); err == nil {
		t.Error("kept a lab without a needs-revert mark")
	}
	if n, err := labctl.ReadNeedsRevert(state, "b1"); err != nil || n != nil {
		t.Errorf("mark %+v, %v; want none", n, err)
	}
}

func TestKeepFailedRefused(t *testing.T) {
	for _, args := range [][]string{{"-env=kind", "D12"}, {"-env=lab", "-stage=s", "-purpose=formal", "T01"}} {
		var stderr bytes.Buffer
		if got := run(t.Context(), append([]string{"-keep-failed", "-evidence=" + t.TempDir()}, args...), io.Discard, &stderr); got != 2 ||
			!strings.Contains(stderr.String(), "-keep-failed is for a check on the lab") {
			t.Errorf("run(%q) = %d, %q; want 2 and the reason", args, got, stderr.String())
		}
	}
}

// An end whose revert or check fails says so, keeps what labctl printed and
// leaves no hash of it.
func TestLabEndFails(t *testing.T) {
	for _, passes := range []string{"neither", "revert", "check"} {
		state, dir := t.TempDir(), t.TempDir()
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1 said\"\n[ \"$1\" = " + passes + " ]\n",
		})
		err := (&labRun{state: state}).end(t.Context(), dir)
		for _, cmd := range []string{"revert", "check"} {
			if err == nil || strings.Contains(err.Error(), "labctl "+cmd) == (cmd == passes) {
				t.Errorf("end = %v with %s passing, want the failures of the others", err, passes)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "end-"+cmd+".txt")); err != nil || string(b) != cmd+" said\n" {
				t.Errorf("end-%s.txt = %q (%v), want what labctl said", cmd, b, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "SHA256SUMS")); err == nil {
			t.Errorf("SHA256SUMS is there with %s passing", passes)
		}
	}
}

// A variant whose setup did not get the lab lock records nothing: the lab
// is another run's.
func TestLabLookWithoutLock(t *testing.T) {
	root, state, dir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	calls := filepath.Join(state, "calls")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"$1\" >>" + calls + "\n",
		filepath.Join(state, "current"):                  "b1\n",
		filepath.Join(root, "hack", "lab", "g3.sh"):      "#!/bin/sh\necho \"g3 $1\" >>" + calls + "\n",
		filepath.Join(root, "driver.sh"):                 "#!/bin/sh\n",
	})
	other, err := labctl.Lock("other", state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	g3.Judges["T95"] = func(string) ([]g1.Observation, error) { return nil, nil }
	t.Cleanup(func() { delete(g3.Judges, "T95") })
	l := &labRun{root: root, state: state, stage: t.TempDir()}
	rn := &g3.Runner{Root: root, Head: "c0ffee", Setup: l.setup, Look: l.look, Files: l.files}
	c := g3.Case{ID: "T95", Driver: "driver.sh", Variants: []g3.Variant{{Name: "one"}}}
	a := g1.Attempt{CaseID: "T95", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(calls); strings.Contains(string(b), "g3 record") {
		t.Errorf("steps\n%s\nwant no g3 record of a lab another run holds", b)
	}
	r := readRun(t, filepath.Join(dir, "one", "run.json"))
	if !slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == "g3-record" && o.Result == "void" }) {
		t.Errorf("observations %+v, want g3-record void", r.Observations)
	}
}
