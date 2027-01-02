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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// heldCooling is how long the block has to be watched without its RelayEpoch,
// twice the 30 s after which a cooled block goes back to service.
const heldCooling = time.Minute

// sliceState is the state that the ResourceSlice of e gives block, or "" if it
// does not have the block.
func sliceState(e sliceEvent, block string) string {
	devices := e.Event.Object.Spec.Devices
	i := slices.IndexFunc(devices, func(d resourceapi.Device) bool { return d.Name == block })
	if i < 0 || e.Event.Type == "DELETED" {
		return ""
	}
	for _, t := range devices[i].Taints {
		if t.Key == "dra.voip/state" {
			return t.Value
		}
	}
	return "Available"
}

// statesIn joins the states that the ResourceSlices give a block, from those
// by the slice's name. It is "" if none has the block.
func statesIn(slice map[string]string) string {
	states := slices.Compact(slices.Sorted(maps.Values(slice)))
	return strings.Join(slices.DeleteFunc(states, func(s string) bool { return s == "" }), " and ")
}

// StaysCooling judges o01-cooling: block was Cooling when its RelayEpoch was
// gone, and was published so until its retirement began, heldCooling or more
// later.
func StaysCooling(block string, events []sliceEvent, gone, retire time.Time, whole bool, err error) g1.Observation {
	var fails, voids []string
	before := ""
	slice := map[string]string{}
	for _, e := range events {
		slice[e.Event.Object.Name] = sliceState(e, block)
		s, at := statesIn(slice), seconds(e.At)
		switch {
		case !at.After(gone):
			before = s
		case !gone.IsZero() && (retire.IsZero() || at.Before(retire)) && s != "Cooling":
			fails = append(fails, fmt.Sprintf("block %s was %q at %s, without its RelayEpoch since %s", block, s, at, gone))
		}
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	if gone.IsZero() || retire.Sub(gone) < heldCooling {
		voids = append(voids, fmt.Sprintf("the RelayEpoch was gone at %s and the retirement began at %s, not %s later", gone, retire, heldCooling))
	}
	if !whole {
		voids = append(voids, "the watch of the ResourceSlices did not run throughout")
	}
	if before != "Cooling" {
		voids = append(voids, fmt.Sprintf("block %q was %q when its RelayEpoch was deleted, not Cooling", block, before))
		// What the block did then says nothing of a Cooling one.
		fails = nil
	}
	return g1.NewObservation("o01-cooling", fails, voids)
}

// neverRegistered returns what the run lacks to be one of the variant
// unregistered: relay-1 on block was ready to register and ended, and its
// RelayEpoch never said that its set was registered or a candidate.
func neverRegistered(dir, block string) []string {
	var ready, ended v1alpha1.RelayEpoch
	if err := errors.Join(readJSON(filepath.Join(dir, "relayepoch-ready.json"), &ready), readJSON(filepath.Join(dir, "relayepoch-ended.json"), &ended)); err != nil {
		return []string{err.Error()}
	}
	var voids []string
	if ready.UID == "" || ready.UID != ended.UID || ready.Spec.Block != block {
		voids = append(voids, fmt.Sprintf("RelayEpochs %q and %q are not one of block %q", ready.UID, ended.UID, block))
	}
	if r, e := ready.Status.Node.Phase, ended.Status.Node.Phase; r != "Registrable" || e != "Ended" {
		voids = append(voids, fmt.Sprintf("relay-1 was %q and then %q, not Registrable and Ended", r, e))
	}
	if k := ended.Status.Kamailio; k.Registered || k.Candidate {
		voids = append(voids, "relay-1's set was registered or a candidate")
	}
	return voids
}

// o01Unregistered judges the run of o01lab.sh's variant unregistered in dir.
func o01Unregistered(dir string) []g1.Observation {
	at, merr := marks(filepath.Join(dir, "marks.tsv"))
	b, berr := os.ReadFile(filepath.Join(dir, "block"))
	block := strings.TrimSpace(string(b))
	events, werr := readRecords[sliceEvent](dir, "resourceslices-watch.jsonl")
	var quarantines v1alpha1.BlockQuarantineList
	qerr := readList(filepath.Join(dir, "blockquarantines.json"), &quarantines)
	obs := append(retirement(dir, block, at, merr),
		StaysCooling(block, events, at["gone"], at["retire"], ran(dir, "resourceslices"), errors.Join(merr, werr)),
		NoQuarantine(quarantines, qerr, "worker-a"))
	voids := neverRegistered(dir, block)
	if berr != nil {
		voids = append(voids, berr.Error())
	}
	return append([]g1.Observation{besideFail(g1.NewObservation("o01-precondition", nil, voids), "o01-setup", obs)}, obs...)
}
