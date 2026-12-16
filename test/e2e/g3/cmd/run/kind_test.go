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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestImages(t *testing.T) {
	const (
		node    = "localhost:5001/dra-voip/dra-voip-node@sha256:aa"
		faults  = "localhost:5001/dra-voip/dra-voip-node@sha256:bb"
		relay   = "localhost:5001/dra-voip/voip-relay@sha256:cc"
		tagged  = "localhost:5001/dra-voip/voip-controller@sha256:dd"
		kindnet = "docker.io/kindest/kindnetd@sha256:ee"
	)
	status := func(image, id string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Image: image, ImageID: id}
	}
	pods := corev1.PodList{Items: []corev1.Pod{
		{Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{status("sha256:11", node)},
			ContainerStatuses: []corev1.ContainerStatus{status("sha256:22", faults), status("docker.io/kindest/kindnetd:v1", kindnet)}}},
		{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{status("sha256:11", node), status("sha256:33", relay),
			status("localhost/dra-voip/voip-controller:dev", tagged)}}},
	}}
	recs := []kind.ImageRecord{{Image: "localhost/dra-voip/dra-voip-node:dev", ImageID: "11"}, {ImageID: "33"},
		{Image: "localhost/dra-voip/voip-controller:dev", ImageID: "44"}}
	ours, tests := images(pods, recs)
	if want := []string{node, faults, relay, tagged}; !slices.Equal(ours, want) {
		t.Errorf("ours = %q, want %q", ours, want)
	}
	if want := []string{faults}; !slices.Equal(tests, want) {
		t.Errorf("tests = %q, want %q", tests, want)
	}
}

func TestImageRecords(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string]string{
		"dra-voip-node.json":           `{"image": "localhost/dra-voip/dra-voip-node:dev", "imageID": "11", "upstream": {"commit": "c0"}}`,
		"dra-voip-node.20261216.x.log": "not a record",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := imageRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Image != "localhost/dra-voip/dra-voip-node:dev" || recs[0].ImageID != "11" || recs[0].Upstream.Commit != "c0" {
		t.Errorf("imageRecords() = %+v, want dra-voip-node.json's record", recs)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := imageRecords(dir); err == nil {
		t.Error("imageRecords() of a broken record = nil error, want one")
	}
}

// look deletes a cluster only when this run's driver made it: its
// cluster.json, which cluster.sh create writes last, is in dir/cluster.
// A cluster of the same name may be another run's, or one kept on purpose.
func TestLookDeletesOnlyItsCluster(t *testing.T) {
	for _, made := range []bool{false, true} {
		root, dir := t.TempDir(), t.TempDir()
		deleted := filepath.Join(root, "deleted")
		files := map[string]string{filepath.Join(root, "hack", "kind", "cluster.sh"): "#!/bin/sh\necho \"$*\" >" + deleted + "\n"}
		if made {
			files[filepath.Join(dir, "cluster", "cluster.json")] = "{}"
		}
		for name, b := range files {
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(b), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		err := kindRun{root: root, name: "dravoip-g1-g3-t00", runtime: "podman"}.look(t.Context(), &g1.VariantRun{}, dir)
		b, _ := os.ReadFile(deleted)
		if want := map[bool]string{false: "", true: "delete dravoip-g1-g3-t00 " + filepath.Join(dir, "cluster") + "\n"}[made]; string(b) != want {
			t.Errorf("a run that made its cluster %v: cluster.sh got %q, want %q", made, b, want)
		}
		if err == nil {
			t.Errorf("a run that made its cluster %v: look() = nil error, want the record's error", made)
		}
	}
}

// The drivers of a case keep their cluster, named DRAVOIP_DEMO_CLUSTER or
// after the case, for the record.
func TestNewKindRun(t *testing.T) {
	c := g3.Case{ID: "D12"}
	t.Setenv("DRAVOIP_DEMO_CLUSTER", "")
	t.Setenv("CONTAINER_RUNTIME", "")
	k, env := newKindRun("/r", c)
	if k.root != "/r" || k.name != "dravoip-g1-g3-d12" || k.runtime != "podman" ||
		!slices.Equal(env, []string{"DEMO_KEEP=1", "DRAVOIP_DEMO_CLUSTER=dravoip-g1-g3-d12"}) {
		t.Errorf("newKindRun() = %+v, %q; want dravoip-g1-g3-d12 on podman, kept", k, env)
	}
	if k.holdsRelay {
		t.Error("D12 holds a relay in its kind record, want not")
	}
	if k, _ := newKindRun("/r", g3.Case{ID: "D03", HoldsRelay: true}); !k.holdsRelay {
		t.Error("D03 does not hold a relay in its kind record, want it to")
	}
	t.Setenv("DRAVOIP_DEMO_CLUSTER", "dravoip-g1-demo-3")
	t.Setenv("CONTAINER_RUNTIME", "docker")
	if k, env := newKindRun("/r", c); k.name != "dravoip-g1-demo-3" || k.runtime != "docker" || env[1] != "DRAVOIP_DEMO_CLUSTER=dravoip-g1-demo-3" {
		t.Errorf("newKindRun() with the slot's name = %+v, %q; want dravoip-g1-demo-3 on docker", k, env)
	}
}

func TestFaults(t *testing.T) {
	dir := t.TempDir()
	var r g1.VariantRun
	if err := faults(&r, dir, "w"); err != nil || len(r.Injections) != 0 {
		t.Fatalf("faults() without fault-hits.log = %v with %d injections, want nil and none", err, len(r.Injections))
	}
	if err := os.WriteFile(filepath.Join(dir, "fault-hits.log"), []byte("prepare/after-intent kill\nprepare/after-cas kill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := faults(&r, dir, "w"); err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, in := range r.Injections {
		if in.Host != "w" || !in.Observed {
			t.Errorf("injection %+v, want one observed on w", in)
		}
		rules = append(rules, in.Rule)
	}
	if want := []string{"prepare/after-intent kill", "prepare/after-cas kill"}; !slices.Equal(rules, want) {
		t.Errorf("injected rules %q, want %q", rules, want)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "fault-hits" && f.Path == "fault-hits.log" }) {
		t.Errorf("files %+v, want fault-hits.log", r.Files)
	}
}

// A kubectl that hangs ends the record at its time limit, and the cluster
// is deleted all the same.
func TestLookTimeout(t *testing.T) {
	root, dir, bin := t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string]string{
		filepath.Join(bin, "kubectl"):                     "#!/bin/sh\nexec sleep 60\n",
		filepath.Join(root, "hack", "kind", "cluster.sh"): "#!/bin/sh\ntouch \"$3/deleted\"\n",
		filepath.Join(dir, "cluster", "cluster.json"): `{"nodes": [{"name": "c-worker",
			"nodeInfo": {"kernelVersion": "6.12", "containerRuntimeVersion": "containerd://2.3.4"}}]}`,
	}
	for name, b := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := kindRun{root: root, name: "c", runtime: "podman", recordFor: 500 * time.Millisecond}
	start := time.Now()
	err := k.look(t.Context(), &g1.VariantRun{}, dir)
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "kubectl") || took > 30*time.Second {
		t.Errorf("look() = %v after %v, want kubectl's error within the limit", err, took)
	}
	if _, err := os.Stat(filepath.Join(dir, "cluster", "deleted")); err != nil {
		t.Errorf("the cluster was not deleted: %v", err)
	}
}
