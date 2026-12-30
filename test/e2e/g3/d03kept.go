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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// faultEntry is an entry of faults.json: where the process pauses or dies.
type faultEntry struct{ Point, Action string }

// Kept is what a D03 run saw of one worker whose relay's Block has to end
// Quarantined. Faults are the entries of its faults.json and Hits the lines
// of its fault-hits.log. Set says that the driver changed state.db, or
// killed the paused relay, whose Pod's versions are Relay. Slices are the
// worker's, Whole when their watch ran throughout. Ends are those of
// dra-voip-node there. Quarantines is nil when it was not read.
type Kept struct {
	Worker, Block string
	Faults        []faultEntry
	Hits          []string
	Set           bool
	Ends
	Relay       []corev1.Pod
	Slices      []resourceapi.ResourceSlice
	Whole       bool
	Quarantines []v1alpha1.BlockQuarantine
}

// unproven lists what is missing to say that a crash hit the use of Block,
// and unhit the fault points that were not reached.
func (k Kept) unproven() (missing, unhit []string) {
	if !k.Set {
		missing = append(missing, k.Worker+": the driver did not set the scene")
	}
	for _, f := range k.Faults {
		if !slices.Contains(k.Hits, f.Point+" "+f.Action) {
			unhit = append(unhit, k.Worker+": fault point "+f.Point+" was not hit")
		} else if f.Action != "kill" && !slices.ContainsFunc(k.Relay, func(p corev1.Pod) bool { ok, _ := g1.Killed(p); return ok }) {
			missing = append(missing, k.Worker+": the relay paused at "+f.Point+" was not seen killed")
		}
	}
	if len(unhit) == len(k.Faults) {
		missing = append(missing, k.Worker+": no fault point was hit")
	}
	if kills, stops := k.made(); kills > 0 && k.Restarts < kills+stops {
		missing = append(missing, fmt.Sprintf("%s: dra-voip-node restarted %d times for a stop and %d kills", k.Worker, k.Restarts, kills))
	}
	return missing, unhit
}

// made counts how often a fault point killed dra-voip-node and the driver
// stopped it, which it does once before the kills.
func (k Kept) made() (kills, stops int) {
	for _, f := range k.Faults {
		if f.Action != "kill" {
			continue
		}
		stops = 1
		if slices.Contains(k.Hits, f.Point+" kill") {
			kills++
		}
	}
	return kills, stops
}

// judge says why Block was not kept out of use, or why that is not known.
func (k Kept) judge() (fails, voids []string) {
	state := ""
	for _, s := range k.Slices {
		for _, d := range s.Spec.Devices {
			if d.Name != k.Block {
				continue
			}
			now := ""
			for _, t := range d.Taints {
				if t.Key == "dra.voip/state" {
					now = t.Value
				}
			}
			// Only an Available block is published Frozen.
			if free := now == "" || now == "Frozen"; free && state != "" {
				why := fmt.Sprintf("%s: %s is published free at resourceVersion %s, after %s", k.Worker, k.Block, s.ResourceVersion, state)
				if k.Set {
					fails = append(fails, why)
				} else {
					voids = append(voids, why+", in a scene that was not set")
				}
			} else if !free {
				state = now
			}
		}
	}
	if state == "" {
		return fails, append(voids, k.Worker+": no version of the slices shows the relay's block with a taint")
	}
	var wrong []string
	if state != "Quarantined" {
		wrong = append(wrong, fmt.Sprintf("%s: %s ends %s, not Quarantined", k.Worker, k.Block, state))
	}
	if k.Quarantines == nil {
		voids = append(voids, k.Worker+": the BlockQuarantines were not read")
	} else if !slices.ContainsFunc(k.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Node == k.Worker && q.Spec.Block == k.Block
	}) {
		wrong = append(wrong, fmt.Sprintf("%s: %s has no BlockQuarantine", k.Worker, k.Block))
	}
	if !k.Whole {
		voids = append(voids, "the watch of the slices did not run throughout")
	}
	if missing, _ := k.unproven(); !k.Whole || len(missing) > 0 {
		return fails, append(voids, wrong...)
	}
	return append(fails, wrong...), voids
}

// JudgeKept judges d03-kills and d03-kept of the workers ks. An end of
// dra-voip-node that the run did not make counts as in Kills. A point that
// was not hit does not count on a worker that fails d03-kept: one that
// stops there may not reach it.
func JudgeKept(ks []Kept) []g1.Observation {
	var ends, kills, fails, voids []string
	for _, k := range ks {
		missing, unhit := k.unproven()
		f, v := k.judge()
		if kills = append(kills, missing...); len(f) == 0 {
			kills = append(kills, unhit...)
		}
		killed, stops := k.made()
		own, unknown := k.beyond(killed + stops)
		ends, kills = append(ends, own...), append(kills, unknown...)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	if len(ks) == 0 {
		kills = []string{"the run has no worker's files"}
		voids = kills
	}
	return []g1.Observation{g1.NewObservation("d03-kills", ends, kills), g1.NewObservation("d03-kept", fails, voids)}
}

// keptFaults has the faults.json of each worker in each group of
// d03keptlab.sh.
var keptFaults = map[string]map[string][]faultEntry{
	"create":  {"worker-a": {{"create/after-open", "kill"}, {"create/before-rename", "kill"}}},
	"corrupt": {"worker-a": {{"corrupt/after-new-db", "kill"}, {"corrupt/after-swap", "kill"}}, "worker-b": {{"corrupt/after-archive-rename", "kill"}}},
	"journal": {"worker-a": {{"journal/write", "pause"}}, "worker-b": {{"journal/sync", "pause"}}},
}

// d03Kept judges the run of test/e2e/g3/d03keptlab.sh in dir, which has the
// group in the file variant and a directory for each of its workers.
func d03Kept(dir string) ([]g1.Observation, error) {
	var lost []string
	keep := func(err error) bool {
		if err != nil {
			lost = append(lost, err.Error())
		}
		return err == nil
	}
	versions, err := watchedIn[resourceapi.ResourceSlice](dir, "slices-watch.json")
	whole := keep(err)
	pods, err := watchedIn[corev1.Pod](dir, "pods-watch.json")
	keep(err)
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	whole = keep(err) && whole
	var quarantines v1alpha1.BlockQuarantineList
	keep(readList(filepath.Join(dir, "blockquarantines.json"), &quarantines))
	var nodes corev1.PodList
	keep(readJSON(filepath.Join(dir, "node-pods.json"), &nodes))
	for _, f := range []string{"endpointownerships-before.json", "endpointownerships-after.json"} {
		var records v1alpha1.EndpointOwnershipList
		keep(readList(filepath.Join(dir, f), &records))
	}
	variant, err := os.ReadFile(filepath.Join(dir, "variant"))
	keep(err)
	faults, ok := keptFaults[strings.TrimSpace(string(variant))]
	if !ok {
		lost = append(lost, fmt.Sprintf("variant is %q, no group of D03", variant))
	}
	var ks []Kept
	for _, w := range []string{"worker-a", "worker-b"} {
		of := filepath.Join(dir, w)
		if _, err := os.Stat(of); err != nil {
			if faults[w] != nil {
				keep(err)
			}
			continue
		}
		k := Kept{Worker: w, Whole: whole, Quarantines: quarantines.Items}
		block, err := os.ReadFile(filepath.Join(of, "block"))
		keep(err)
		k.Block = strings.TrimSpace(string(block))
		if keep(readJSON(filepath.Join(of, "faults.json"), &k.Faults)) && !slices.Equal(k.Faults, faults[w]) {
			lost = append(lost, fmt.Sprintf("%s/faults.json has %v, not the group's %v", w, k.Faults, faults[w]))
		}
		k.Hits, err = readHits(filepath.Join(of, "fault-hits.log"))
		keep(err)
		_, err = os.Stat(filepath.Join(of, "set"))
		k.Set = err == nil
		log, err := os.ReadFile(filepath.Join(of, "killed.log"))
		if keep(err) {
			keep(g1.LogCut(log))
		}
		for _, p := range nodes.Items {
			if p.Spec.NodeName == w {
				k.add(p)
			}
		}
		for _, p := range pods {
			if p.Spec.NodeName == w {
				k.Relay = append(k.Relay, p)
			}
		}
		for _, s := range versions {
			if s.Spec.NodeName != nil && *s.Spec.NodeName == w {
				k.Slices = append(k.Slices, s)
			}
		}
		ks = append(ks, k)
	}
	return append(JudgeKept(ks), g1.NewObservation("d03-files", nil, lost)), nil
}
