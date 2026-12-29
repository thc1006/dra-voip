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
	"slices"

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
// worker's, Whole when their watch ran throughout. Restarts counts those of
// dra-voip-node there. Quarantines is nil when it was not read.
type Kept struct {
	Worker, Block string
	Faults        []faultEntry
	Hits          []string
	Set           bool
	Restarts      int
	Relay         []corev1.Pod
	Slices        []resourceapi.ResourceSlice
	Whole         bool
	Quarantines   []v1alpha1.BlockQuarantine
}

// unproven lists what is missing to say that a crash hit the use of Block,
// and unhit the fault points that were not reached.
func (k Kept) unproven() (missing, unhit []string) {
	if !k.Set {
		missing = append(missing, k.Worker+": the driver did not set the scene")
	}
	kills := 0
	for _, f := range k.Faults {
		if !slices.Contains(k.Hits, f.Point+" "+f.Action) {
			unhit = append(unhit, k.Worker+": fault point "+f.Point+" was not hit")
		} else if f.Action == "kill" {
			kills++
		} else if !slices.ContainsFunc(k.Relay, func(p corev1.Pod) bool { ok, _ := g1.Killed(p); return ok }) {
			missing = append(missing, k.Worker+": the relay paused at "+f.Point+" was not seen killed")
		}
	}
	if len(unhit) == len(k.Faults) {
		missing = append(missing, k.Worker+": no fault point was hit")
	}
	// The driver's stop is a restart too.
	if kills > 0 && k.Restarts <= kills {
		missing = append(missing, fmt.Sprintf("%s: dra-voip-node restarted %d times for a stop and %d kills", k.Worker, k.Restarts, kills))
	}
	return missing, unhit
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

// JudgeKept judges d03-kills and d03-kept of the workers ks. A point that
// was not hit does not count on a worker that fails d03-kept: one that
// stops there may not reach it.
func JudgeKept(ks []Kept) []g1.Observation {
	var kills, fails, voids []string
	for _, k := range ks {
		missing, unhit := k.unproven()
		f, v := k.judge()
		if kills = append(kills, missing...); len(f) == 0 {
			kills = append(kills, unhit...)
		}
		fails, voids = append(fails, f...), append(voids, v...)
	}
	if len(ks) == 0 {
		kills = []string{"the run has no worker's files"}
		voids = kills
	}
	return []g1.Observation{g1.NewObservation("d03-kills", nil, kills), g1.NewObservation("d03-kept", fails, voids)}
}
