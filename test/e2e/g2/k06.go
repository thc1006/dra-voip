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

package g2

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Process is a process on a node, by its PID and its start time in clock
// ticks after boot, which tell a new process from one with a reused PID.
type Process struct {
	PID   int    `json:"pid"`
	Ticks uint64 `json:"startTicks"`
	Comm  string `json:"comm"`
}

// SecondStart is what a run left in which kubelet starts a relay's
// container again in the same Pod after its RTPengine, Killed, was
// killed. Claim is the relay's claim, Record the record of dra-voip-node
// on its node from Mark, its last event before the kill, and Samples
// every process the relay container ran from before the kill until
// SampledUntil; the run watched until WindowEnd. Epochs, Quarantines and
// Slices are what the API held, the slices as a watch saw them, without
// a break if Whole.
type SecondStart struct {
	Claim                   resourceapi.ResourceClaim
	Killed                  Process
	Samples                 []Process
	SampledUntil, WindowEnd time.Time
	Record                  []events.Event
	Mark                    events.Event
	Epochs                  []v1alpha1.RelayEpoch
	Quarantines             []v1alpha1.BlockQuarantine
	Slices                  []resourceapi.ResourceSlice
	Whole                   bool
}

// SecondStartAs judges kind, such as k06-second-start: from Mark on,
// AuthorizeStart of the claim is refused with AlreadyAuthorized and
// answers nothing else; the claim keeps one RelayEpoch; its block goes to
// Quarantined, with a BlockQuarantine for UnplannedEnd, and no later
// event moves it; no RTPengine starts after the killed one; and once a
// slice version taints the block's device Quarantined, every later one
// does. No refusal, or a record with a gap, voids it.
func SecondStartAs(kind string, s SecondStart) g1.Observation {
	var fails, voids []string
	uid := string(s.Claim.UID)
	var pool, block string
	if a := s.Claim.Status.Allocation; a != nil && len(a.Devices.Results) == 1 {
		pool, block = a.Devices.Results[0].Pool, a.Devices.Results[0].Device
	}
	after, ok := g1.Since(s.Record, s.Mark)
	if !ok {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", s.Mark.Seq)})
	}
	refused, quarantined := 0, false
	for _, e := range after {
		var d struct{ Claim, Result, Block, To string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "authorize-result" && d.Claim == uid && d.Result == "AlreadyAuthorized":
			refused++
		case e.Kind == "authorize-result" && d.Claim == uid:
			fails = append(fails, fmt.Sprintf("AuthorizeStart of claim %s answered %s in event %d", uid, d.Result, e.Seq))
		case e.Kind == "block-state" && d.Block == block && quarantined:
			fails = append(fails, fmt.Sprintf("event %d moved %s out of Quarantined to %s", e.Seq, block, d.To))
		case e.Kind == "block-state" && d.Block == block && d.To == "Quarantined":
			quarantined = true
		}
	}
	if refused == 0 {
		voids = append(voids, fmt.Sprintf("no AuthorizeStart of claim %s was refused with AlreadyAuthorized", uid))
	}
	if !quarantined {
		fails = append(fails, fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block))
	}
	if !slices.ContainsFunc(s.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block && q.Spec.Reason == "UnplannedEnd" }) {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s for UnplannedEnd", block))
	}
	if n := len(slices.DeleteFunc(slices.Clone(s.Epochs), func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID != uid })); n != 1 {
		fails = append(fails, fmt.Sprintf("claim %s has %d RelayEpochs, not 1", uid, n))
	}
	for _, p := range s.Samples {
		if p.Comm == "rtpengine" && p.Ticks > s.Killed.Ticks {
			fails = append(fails, fmt.Sprintf("rtpengine %d started at tick %d, after the killed one", p.PID, p.Ticks))
			break
		}
	}
	if s.SampledUntil.Before(s.WindowEnd) {
		voids = append(voids, fmt.Sprintf("the samples end at %s, before the window ends at %s", s.SampledUntil, s.WindowEnd))
	}
	tainted := false
	for _, sl := range s.Slices {
		i := slices.IndexFunc(sl.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block })
		switch {
		case sl.Spec.Pool.Name != pool || i < 0:
		case g1.DeviceState(sl.Spec.Devices[i]) == "Quarantined":
			tainted = true
		case tainted:
			fails = append(fails, fmt.Sprintf("slice %s at resourceVersion %s publishes %s without its Quarantined taint", sl.Name, sl.ResourceVersion, block))
		}
	}
	switch {
	case !s.Whole:
		voids = append(voids, "the watch of the slices broke before the end")
	case !tainted:
		fails = append(fails, fmt.Sprintf("no slice version taints %s Quarantined", block))
	}
	return g1.NewObservation(kind, fails, voids)
}
