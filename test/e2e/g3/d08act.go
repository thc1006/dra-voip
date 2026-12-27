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

package g3

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// NodeAct is what D08's driver did to dra-voip-node on relay-a's node at
// the mark node-delete, by Variant, and what it saw: dra-voip-node's Pods
// there and the InvocationID of the systemd unit it restarted, before and
// after, and the blocks of the cluster.
// Image is the one the upgrade asks for and HelmRC helm's exit code.
type NodeAct struct {
	Variant       string
	Before, After []corev1.Pod
	UnitBefore    string
	UnitAfter     string
	Image, HelmRC string
	Blocks        [2]Cluster
}

// replaces reports whether the act ends dra-voip-node's process.
func (a NodeAct) replaces() bool {
	return a.Variant != "kubelet-restarted" && a.Variant != "containerd-restarted"
}

// notDone says why a does not show that its variant took place.
func (a NodeAct) notDone() []string {
	if !a.replaces() {
		if a.UnitBefore == "" || a.UnitAfter == "" || a.UnitBefore == a.UnitAfter {
			return []string{fmt.Sprintf("%s: the unit's InvocationID was %q before and is %q after", a.Variant, a.UnitBefore, a.UnitAfter)}
		}
		return nil
	}
	if len(a.Before) != 1 || len(a.After) != 1 {
		return []string{fmt.Sprintf("%d dra-voip-node Pods on relay-a's node before, %d after, not one each", len(a.Before), len(a.After))}
	}
	b, n := a.Before[0], a.After[0]
	switch a.Variant {
	case "node-pod-deleted":
		if n.UID == b.UID {
			return []string{fmt.Sprintf("dra-voip-node's Pod %s was not replaced", b.UID)}
		}
	case "node-sigkill":
		if n.UID != b.UID || restarts(n) <= restarts(b) || !sigkilled(n) {
			return []string{fmt.Sprintf("dra-voip-node's Pod %s with %d restarts, after %s with %d, does not show a container ended by SIGKILL",
				n.UID, restarts(n), b.UID, restarts(b))}
		}
	case "node-upgraded":
		if a.Image == "" || runsImage(b, a.Image) {
			return []string{fmt.Sprintf("dra-voip-node ran the upgrade's image %q before it", a.Image)}
		}
	default:
		return []string{fmt.Sprintf("variant %q", a.Variant)}
	}
	return nil
}

// sigkilled reports whether a container of p last ended by SIGKILL that was
// not the kernel's for want of memory.
func sigkilled(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
		t := s.LastTerminationState.Terminated
		return t != nil && t.ExitCode == 137 && t.Reason != "OOMKilled"
	})
}

func runsImage(p corev1.Pod, image string) bool {
	return len(p.Spec.Containers) == 1 && p.Spec.Containers[0].Image == image
}

// NodeUpgraded judges d08-node-upgraded: helm succeeded, and a new Pod of
// dra-voip-node runs the image it was given.
func NodeUpgraded(a NodeAct) g1.Observation {
	var fails, voids []string
	if a.HelmRC != "" && a.HelmRC != "0" {
		fails = append(fails, "helm upgrade exited with "+a.HelmRC)
	}
	if len(a.Before) != 1 || len(a.After) != 1 {
		voids = append(voids, fmt.Sprintf("%d dra-voip-node Pods on relay-a's node before, %d after, not one each", len(a.Before), len(a.After)))
	} else if runsImage(a.Before[0], a.Image) {
		voids = append(voids, "the upgrade's image is the one dra-voip-node ran before it")
	} else if n := a.After[0]; n.UID == a.Before[0].UID || a.Image != "" && !runsImage(n, a.Image) {
		fails = append(fails, fmt.Sprintf("after the upgrade to %s dra-voip-node's Pod is %s, before %s", a.Image, n.UID, a.Before[0].UID))
	}
	return g1.NewObservation("d08-node-upgraded", fails, voids)
}

// BlocksUnchanged judges d08-blocks-unchanged: dra-voip-node publishes the
// same devices in the same states, with the same RelayEpochs, and no
// BlockQuarantine appeared.
func BlocksUnchanged(a NodeAct) g1.Observation {
	fails, voids := blocksKept(a.Blocks[0], a.Blocks[1], a.Variant)
	return g1.NewObservation("d08-blocks-unchanged", fails, voids)
}

// observations are the act's own.
func (a NodeAct) observations() []g1.Observation {
	obs := []g1.Observation{BlocksUnchanged(a)}
	if a.Variant == "node-upgraded" {
		obs = append(obs, NodeUpgraded(a))
	}
	return obs
}

// readAct reads the act of the run in dir and notes in unread what it
// cannot read. It is nil for a run whose driver recorded none.
func readAct(dir string, unread g1.Unread) *NodeAct {
	text := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		s := strings.TrimSpace(string(b))
		if err == nil && s == "" {
			err = errors.New("the file is empty")
		}
		unread.Note(name, err)
		return s
	}
	if _, err := os.Stat(filepath.Join(dir, "node-before.json")); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(filepath.Join(dir, "variant")); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	a := &NodeAct{Variant: text("variant")}
	var pods [2]corev1.PodList
	for i, when := range []string{"before", "after"} {
		c := &a.Blocks[i]
		c.Unread = map[string]bool{}
		for name, v := range map[string]any{"node": &pods[i], "relayepochs": &listOf{&c.Epochs}, "resourceslices": &listOf{&c.Slices},
			"blockquarantines": &listOf{&c.Quarantines}} {
			file := name + "-" + when + ".json"
			err := readJSON(filepath.Join(dir, file), v)
			unread.Note(file, err)
			c.Unread[name] = err != nil
		}
	}
	a.Before, a.After = pods[0].Items, pods[1].Items
	if !a.replaces() {
		a.UnitBefore, a.UnitAfter = text("unit-before.txt"), text("unit-after.txt")
		return a
	}
	if a.Variant == "node-upgraded" {
		a.Image, a.HelmRC = text("node-image"), text("helm-rc.txt")
	}
	return a
}

// listOf decodes the items of a kubectl list into Items.
type listOf struct{ Items any }
