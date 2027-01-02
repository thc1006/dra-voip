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
	"bytes"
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

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// connectWait is how long the driver gives relay-a to connect to the
// dra-voip-node that is Ready again.
const connectWait = 60 * time.Second

// endLog is the log of relay-a's dra-voip-node that the runner takes once the
// driver has ended.
const endLog = "record/dra-voip-node-worker-a.log"

// NodeAct is what D08's driver did to dra-voip-node on relay-a's node at
// the mark node-delete, by Variant, and what it saw: dra-voip-node's Pods
// there and the InvocationID of the systemd unit it restarted, before and
// after, the blocks of the cluster, and the logs of dra-voip-node after it
// and at the run's end.
// Image is the one the upgrade asks for and HelmRC the exit code of helm, or
// of the rollout after it.
// node-rolled-back upgrades, rolls back and upgrades again: HelmRC has the
// three exit codes, and Steps the Pods after the first and the second.
type NodeAct struct {
	Variant         string
	Before, After   []corev1.Pod
	UnitBefore      string
	UnitAfter       string
	Image, HelmRC   string
	Steps           [2][]corev1.Pod
	Blocks          [2]Cluster
	Events, End     []events.Event
	RelayProtocol   string
	ConnectDeadline bool // the driver waited connectWait for relay-a
}

// replaces reports whether the act ends dra-voip-node's process.
func (a NodeAct) replaces() bool {
	return a.Variant != "kubelet-restarted" && a.Variant != "containerd-restarted"
}

// upgrades reports whether helm changes dra-voip-node's image in the act.
func (a NodeAct) upgrades() bool {
	return a.Variant == "node-upgraded" || a.Variant == "node-rolled-back"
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
	case "node-upgraded", "node-rolled-back":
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

// NodeUpgraded judges d08-node-upgraded: each helm succeeded, and after it
// a new Pod of dra-voip-node runs the image asked for, which after the
// rollback is the first one.
func NodeUpgraded(a NodeAct) g1.Observation {
	const kind = "d08-node-upgraded"
	var fails, voids []string
	type step struct {
		name, image string
		pods        []corev1.Pod
	}
	first := ""
	if len(a.Before) == 1 && len(a.Before[0].Spec.Containers) == 1 {
		first = a.Before[0].Spec.Containers[0].Image
	}
	same := first != "" && first == a.Image
	if same {
		voids = append(voids, "the upgrade's image is the one dra-voip-node ran before it")
	}
	steps := []step{{"upgrade", a.Image, a.After}}
	if a.Variant == "node-rolled-back" {
		steps = []step{{"upgrade", a.Image, a.Steps[0]}, {"rollback", first, a.Steps[1]}, {"second upgrade", a.Image, a.After}}
	}
	codes := strings.Fields(a.HelmRC)
	if len(codes) != len(steps) {
		voids = append(voids, fmt.Sprintf("helm's exit codes are %q, not %d", codes, len(steps)))
	}
	last := a.Before
	for i, s := range steps {
		if i < len(codes) && codes[i] != "0" {
			fails = append(fails, fmt.Sprintf("helm of the %s or its rollout exited with %s", s.name, codes[i]))
		}
		if len(last) != 1 || len(s.pods) != 1 {
			voids = append(voids, fmt.Sprintf("%d dra-voip-node Pods on relay-a's node before the %s, %d after, not one each", len(last), s.name, len(s.pods)))
		} else if n := s.pods[0]; !same && (n.UID == last[0].UID || s.image != "" && !runsImage(n, s.image)) {
			fails = append(fails, fmt.Sprintf("after the %s to %s dra-voip-node's Pod is %s, before %s", s.name, s.image, n.UID, last[0].UID))
		}
		last = s.pods
	}
	return g1.NewObservation(kind, fails, voids)
}

// BlocksUnchanged judges d08-blocks-unchanged: dra-voip-node publishes the
// same devices in the same states, with the same RelayEpochs, and no
// BlockQuarantine appeared.
func BlocksUnchanged(a NodeAct) g1.Observation {
	fails, voids := blocksKept(a.Blocks[0], a.Blocks[1], a.Variant)
	return g1.NewObservation("d08-blocks-unchanged", fails, voids)
}

// RelayAnswered judges d08-relay-answered: after the act the relay of
// epoch, one of protocol 2, connected to dra-voip-node, which found its
// record and, for relay-a, whose Relay is "", took its drain report.
func RelayAnswered(a NodeAct, relay, epoch string, act time.Time) g1.Observation {
	const kind = "d08-relay-answered"
	if epoch == "" || act.IsZero() {
		return g1.NewObservation(kind, nil, []string{"the relay's epoch or the time of the act is not known"})
	}
	for _, e := range a.Events {
		var d struct{ Epoch string }
		if e.Kind == "relay-connected" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == epoch && e.Realtime >= act.UnixNano() {
			if relay != "" { // relay-c runs on
				return g1.NewObservation(kind, nil, nil)
			}
			fails, voids := a.reported(epoch, act)
			return g1.NewObservation(kind, fails, voids)
		}
	}
	why := []string{fmt.Sprintf("dra-voip-node's log has no connection of the relay's epoch %s after the act", epoch)}
	if !a.ConnectDeadline {
		return g1.NewObservation(kind, nil, append(why, fmt.Sprintf("the driver did not wait %s for one", connectWait)))
	}
	return g1.NewObservation(kind, why, nil)
}

// reported says why dra-voip-node did not take the drain report of epoch
// after act, or why this is not known. When it takes the report, the epoch's
// block goes from Serving to Draining.
func (a NodeAct) reported(epoch string, act time.Time) (fails, voids []string) {
	i := slices.IndexFunc(a.Blocks[0].Epochs, func(e v1alpha1.RelayEpoch) bool { return e.Spec.Epoch == epoch })
	if i < 0 {
		return nil, []string{fmt.Sprintf("the RelayEpochs before the act have no epoch %s", epoch)}
	}
	block := a.Blocks[0].Epochs[i].Spec.Block
	for _, e := range a.End {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block || d.From != "Serving" || e.Realtime < act.UnixNano() {
			continue
		}
		if d.To != "Draining" {
			fails = append(fails, fmt.Sprintf("block %s went from Serving to %s, so no drain report of its relay was taken", block, d.To))
		}
		return fails, nil
	}
	return nil, []string{fmt.Sprintf("%s does not show block %s leave Serving after the act", endLog, block)}
}

// observations are the act's own, for the identity lines of relay before it
// and the script's marks.
func (a NodeAct) observations(relay string, before []string, at map[string]time.Time) []g1.Observation {
	obs := []g1.Observation{BlocksUnchanged(a)}
	if a.upgrades() {
		obs = append(obs, NodeUpgraded(a))
	}
	// Under protocol 1 dra-voip-node records no connection.
	if a.replaces() && a.RelayProtocol != "1" {
		obs = append(obs, RelayAnswered(a, relay, epochOf(before), at["node-delete"]))
	}
	return obs
}

// epochOf returns the epoch of the identity lines, or "".
func epochOf(lines []string) string {
	for _, l := range lines {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "epoch" {
			return f[2]
		}
	}
	return ""
}

// readAct reads the act of the run in dir and notes in unread what it
// cannot read. It is nil for a run whose driver recorded none.
func readAct(dir string, at map[string]time.Time, unread g1.Unread) *NodeAct {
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
			err := readList(filepath.Join(dir, file), v)
			unread.Note(file, err)
			c.Unread[name] = err != nil
		}
	}
	a.Before, a.After = pods[0].Items, pods[1].Items
	if !a.replaces() {
		a.UnitBefore, a.UnitAfter = text("unit-before.txt"), text("unit-after.txt")
		return a
	}
	if a.upgrades() {
		a.Image, a.HelmRC = text("node-image"), text("helm-rc.txt")
	}
	if a.Variant == "node-rolled-back" {
		for i, name := range []string{"node-step-1.json", "node-step-2.json"} {
			var pods corev1.PodList
			unread.Note(name, readJSON(filepath.Join(dir, name), &pods))
			a.Steps[i] = pods.Items
		}
	}
	if a.RelayProtocol = text("relay-protocol"); a.RelayProtocol == "1" {
		return a
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err == nil {
		err = g1.LogCut(log)
	}
	var rerr error
	a.Events, rerr = g1.ReadEvents(bytes.NewReader(log))
	unread.Note("node-after.log", errors.Join(err, rerr))
	var lacks string
	if a.End, lacks = wholeEvents(filepath.Join(dir, endLog)); lacks != "" {
		unread.Note(endLog, errors.New(lacks))
	}
	ready, ok := at["node-ready"]
	a.ConnectDeadline = ok && at["connect-wait"].Sub(ready) >= connectWait
	return a
}

// listOf decodes the items of a kubectl list into Items.
type listOf struct{ Items any }
