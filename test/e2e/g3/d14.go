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

// Package g3 judges the G3 checks that run on kind, from the files their
// scripts write.
package g3

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// staleReasons are the BlockQuarantine reasons of reconcile rows 10 and
// 13, which find the local state behind its record.
var staleReasons = []string{"DuplicateIdentity", "LocalStateStale"}

// StaleReason judges d14-stale-reason: each block of node's record has a
// BlockQuarantine that before did not list, and each such one is for row
// 10 or 13.
func StaleReason(node string, blocks []string, before, after []v1alpha1.BlockQuarantine) g1.Observation {
	if len(blocks) == 0 {
		return observation("d14-stale-reason", nil, []string{"the record has no blocks"})
	}
	old := map[string]bool{}
	for _, q := range before {
		old[q.Name] = true
	}
	var fails []string
	for _, b := range blocks {
		found := false
		for _, q := range after {
			if old[q.Name] || q.Spec.Node != node || q.Spec.Block != b {
				continue
			}
			found = true
			if !slices.Contains(staleReasons, q.Spec.Reason) {
				fails = append(fails, fmt.Sprintf("BlockQuarantine %s of %s has reason %q", q.Name, b, q.Spec.Reason))
			}
		}
		if !found {
			fails = append(fails, fmt.Sprintf("%s on %s has no new BlockQuarantine", b, node))
		}
	}
	return observation("d14-stale-reason", fails, nil)
}

// D14 judges the run of test/e2e/g3/d14.sh in dir with D07's checks of
// the node's return and StaleReason.
func D14(dir string) ([]g1.Observation, error) {
	var copied, granted, after v1alpha1.EndpointOwnership
	var epochs v1alpha1.RelayEpochList
	var before, quarantines v1alpha1.BlockQuarantineList
	var relay corev1.Pod
	for name, v := range map[string]any{"eo-copy.json": &copied, "eo-granted.json": &granted, "eo-after.json": &after,
		"relayepochs-copy.json": &epochs, "blockquarantines-before.json": &before,
		"blockquarantines-after.json": &quarantines, "relay-1-after.json": &relay} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err != nil {
		return nil, err
	}
	if len(granted.Spec.Owners) == 0 {
		return nil, errors.New("eo-granted.json: the record has no owner")
	}
	node := granted.Spec.Owners[len(granted.Spec.Owners)-1].NodeName
	r := g1.Recovery{Node: node, Kill: true, Conflicts: [2]int{len(granted.Status.Conflicts), len(after.Status.Conflicts)}}
	for _, b := range granted.Spec.Blocks {
		r.Blocks = append(r.Blocks, b.Name)
	}
	switch {
	case len(epochs.Items) > 0:
		r.Setup = fmt.Sprintf("the copy was taken with %d RelayEpochs", len(epochs.Items))
	case granted.Status.Generation <= copied.Status.Generation:
		r.Setup = fmt.Sprintf("the record's generation went from %d to %d, not on", copied.Status.Generation, granted.Status.Generation)
	}
	_, err = os.Stat(filepath.Join(dir, "node-back"))
	r.Restarted = err == nil
	if r.Record, err = g1.ReadEvents(bytes.NewReader(log)); err != nil {
		return nil, err
	}
	if r.Slices, err = watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil
	r.Quarantines = quarantines.Items
	// relay-1's Pod never restarts a container, so the kill fails it.
	r.Killed, r.Relay = relay.Status.Phase == corev1.PodFailed, "phase "+string(relay.Status.Phase)
	return []g1.Observation{g1.Away(r), g1.FailClosed(r), StaleReason(node, r.Blocks, before.Items, quarantines.Items)}, nil
}
