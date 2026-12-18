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
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// kindRun is what a Runner's Look needs on kind: the repository, the
// name and container runtime of the cluster a driver keeps, whether the
// case holds a relay, and how long the record may take.
type kindRun struct {
	root, name, runtime string
	holdsRelay          bool
	recordFor           time.Duration
}

// newKindRun is the kind cluster of case c's runs, DRAVOIP_DEMO_CLUSTER or
// else dravoip-g1-g3-CASE on CONTAINER_RUNTIME or podman, with whether c
// holds a relay, and what its drivers add to their environment: the name,
// and DEMO_KEEP=1, so that they keep the cluster for the record.
func newKindRun(root string, c g3.Case) (kindRun, []string) {
	k := kindRun{root: root, name: cmp.Or(os.Getenv("DRAVOIP_DEMO_CLUSTER"), "dravoip-g1-g3-"+strings.ToLower(c.ID)),
		runtime: cmp.Or(os.Getenv("CONTAINER_RUNTIME"), "podman"), holdsRelay: c.HoldsRelay, recordFor: 5 * time.Minute}
	return k, []string{"DEMO_KEEP=1", "DRAVOIP_DEMO_CLUSTER=" + k.name}
}

// look records what a run on kind ran on from the cluster its driver kept
// in dir/cluster, and then deletes the cluster. A run whose driver made
// none, as cluster.sh create's last step, cluster.json, shows, deletes
// nothing: the name may be another run's cluster, or one kept on purpose.
func (k kindRun) look(ctx context.Context, r *g1.VariantRun, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "cluster", "cluster.json")); err != nil {
		return fmt.Errorf("the driver made no cluster: %w", err)
	}
	rctx, cancel := context.WithTimeout(ctx, k.recordFor)
	defer cancel()
	err := k.record(rctx, r, dir)
	// A canceled run's cluster is deleted too.
	_, derr := kind.CommandContext(context.WithoutCancel(ctx), k.root, "hack/kind/cluster.sh", "delete", k.name, filepath.Join(dir, "cluster"))
	return errors.Join(err, derr)
}

// kubectl runs kubectl on the cluster of the run in dir.
func (k kindRun) kubectl(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return kind.CommandContext(ctx, k.root, "kubectl", append([]string{"--kubeconfig", filepath.Join(dir, "cluster", "kubeconfig")}, args...)...)
}

// record adds to r the cluster's cluster.json, the images and witness
// sources of its Pods, and on each node of dra-voip-node its containerd's
// CDI module and the self-check in dra-voip-node's log.
func (k kindRun) record(ctx context.Context, r *g1.VariantRun, dir string) error {
	if err := r.ReadCluster(filepath.Join(dir, "cluster")); err != nil {
		return err
	}
	b, err := k.kubectl(ctx, dir, "get", "pods", "-A", "-o", "json")
	if err == nil {
		err = r.Save(dir, "record-pods", "api-snapshot", "record/pods.json", b)
	}
	var pods corev1.PodList
	if err == nil {
		err = json.Unmarshal(b, &pods)
	}
	recs, rerr := imageRecords(filepath.Join(k.root, "_output", "images"))
	if err := errors.Join(err, rerr); err != nil {
		return err
	}
	ours, tests := images(pods, recs)
	if err := r.NotePods(b, ours, tests, recs); err != nil {
		return err
	}
	if err := faults(r, dir, k.name+"-worker"); err != nil {
		return err
	}
	if k.holdsRelay {
		r.Observations = append(r.Observations, g3.StartDeadline(pods.Items))
	}
	var errs []error
	for _, p := range pods.Items {
		if p.Namespace == "dra-voip-system" && p.Labels["app.kubernetes.io/name"] == "dra-voip-node" {
			errs = append(errs, k.node(ctx, r, dir, p.Name, p.Spec.NodeName))
		}
	}
	return errors.Join(errs...)
}

// node adds to r the CDI module of node's containerd and the self-check
// in the log of pod, dra-voip-node's Pod there.
func (k kindRun) node(ctx context.Context, r *g1.VariantRun, dir, pod, node string) error {
	exe, err := kind.CommandContext(ctx, k.root, k.runtime, "exec", node, "sh", "-c", g1.ContainerdExe)
	if err != nil {
		return err
	}
	info, err := buildinfo.Read(bytes.NewReader(exe))
	if err == nil {
		err = r.NoteContainerd(node, info)
	}
	if err == nil {
		err = r.Save(dir, runjson.ID("containerd-"+node), "harness-log", "record/containerd-"+node+".txt", []byte(info.String()))
	}
	if err != nil {
		return fmt.Errorf("%s's containerd: %w", node, err)
	}
	log, err := k.kubectl(ctx, dir, "logs", "-n", "dra-voip-system", pod, "--all-containers")
	if err == nil {
		err = r.Save(dir, runjson.ID("dra-voip-node-"+node), "component-log", "record/dra-voip-node-"+node+".log", log)
	}
	if err != nil {
		return err
	}
	events, err := g1.ReadEvents(bytes.NewReader(log))
	if err != nil {
		return fmt.Errorf("%s's dra-voip-node log: %w", pod, err)
	}
	r.NoteSelfChecks(node, events)
	return nil
}

// faults adds to r a fault injection for each line of the fault-hits.log
// that a driver copied into dir from node, the first worker, where the
// demo's drivers set their faults.
func faults(r *g1.VariantRun, dir, node string) error {
	hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = r.Save(dir, "fault-hits", "harness-log", "fault-hits.log", hits)
	}
	if err != nil {
		return err
	}
	r.NoteFaults(node, hits)
	return nil
}

// imageRecords reads the build records hack/build-images.sh wrote to dir.
func imageRecords(dir string) ([]kind.ImageRecord, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var recs []kind.ImageRecord
	for _, f := range files {
		b, err := os.ReadFile(f)
		var rec kind.ImageRecord
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// images returns the references of our images that the Pods ran, those
// cluster.sh loaded into the cluster's registry, and of them the test
// builds, such as D03's fault build of dra-voip-node: those of no record
// in recs. containerd names an image by its ID, or by the tag it was
// loaded under, as g1's NotePods matches them.
func images(pods corev1.PodList, recs []kind.ImageRecord) (ours, tests []string) {
	for _, p := range pods.Items {
		for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if !strings.Contains(s.ImageID, "/dra-voip/") || slices.Contains(ours, s.ImageID) {
				continue
			}
			ours = append(ours, s.ImageID)
			if !slices.ContainsFunc(recs, func(rec kind.ImageRecord) bool { return s.Image == rec.Image || s.Image == "sha256:"+rec.ImageID }) {
				tests = append(tests, s.ImageID)
			}
		}
	}
	return ours, tests
}
