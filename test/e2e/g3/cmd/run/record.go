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
	"fmt"
	"runtime/debug"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// notePods keeps b, an API snapshot of the cluster's Pods, in dir as
// record/pods.json and adds to r the images and witness sources of ours,
// with their build records recs, and g3-start-deadline when the case
// holds a relay. loaded has the IDs of the images on the nodes, for those
// that have no build record.
func notePods(r *g1.VariantRun, dir string, b []byte, recs, loaded []kind.ImageRecord, holdsRelay bool) (corev1.PodList, error) {
	var pods corev1.PodList
	err := json.Unmarshal(b, &pods)
	if err == nil {
		err = r.Save(dir, "record-pods", "api-snapshot", "record/pods.json", b)
	}
	if err != nil {
		return pods, err
	}
	ours, tests := images(pods, recs)
	if err := r.NotePods(b, ours, tests, slices.Concat(recs, loaded)); err != nil {
		return pods, err
	}
	if holdsRelay {
		r.Observations = append(r.Observations, g3.StartDeadline(pods.Items))
	}
	return pods, nil
}

// noteNode keeps in dir/record the build information of node's containerd
// and the log of its dra-voip-node, and adds to r the CDI module of the
// one and the self-check in the other.
func noteNode(r *g1.VariantRun, dir, node string, info *debug.BuildInfo, log []byte) error {
	err := r.NoteContainerd(node, info)
	if err == nil {
		err = r.Save(dir, runjson.ID("containerd-"+node), "harness-log", "record/containerd-"+node+".txt", []byte(info.String()))
	}
	if err == nil {
		err = r.Save(dir, runjson.ID("dra-voip-node-"+node), "component-log", "record/dra-voip-node-"+node+".log", log)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", node, err)
	}
	events, err := g1.ReadEvents(bytes.NewReader(log))
	if err != nil {
		return fmt.Errorf("%s's dra-voip-node log: %w", node, err)
	}
	r.NoteSelfChecks(node, events)
	return nil
}
