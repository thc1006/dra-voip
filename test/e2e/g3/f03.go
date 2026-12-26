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
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Deleted is what F03's run saw: F02's, each version of the RelayEpochs a
// watch saw, and the BlockQuarantines at the end.
type Deleted struct {
	Cut
	Epochs      []Seen[v1alpha1.RelayEpoch]
	Quarantines []v1alpha1.BlockQuarantine
}

// claimDeleted returns when relay-a's claim was first seen deleted: its
// deletionTimestamp, or, for a claim gone without one, when the watch got
// its DELETED event. It returns a zero time when neither was seen.
func (c Cut) claimDeleted() time.Time {
	for _, cl := range c.Claims {
		switch {
		case cl.Object.UID != c.Claim.UID:
		case cl.Object.DeletionTimestamp != nil:
			return cl.Object.DeletionTimestamp.UTC()
		case cl.Type == "DELETED":
			return cl.At
		}
	}
	return time.Time{}
}

// deleteAt returns when the variant's delete was made: in pod, when the
// driver marked relay-a's forced delete; in claim, when relay-a's claim
// was first seen deleted. It returns a zero time when neither was seen.
func (c Cut) deleteAt() time.Time {
	if c.Variant == "pod" {
		return c.Steps["variant-step"]
	}
	return c.claimDeleted()
}

// F03Precondition judges f03-precondition: F02's run could be judged, as
// held says, and the API server accepted the variant's delete inside the
// cut.
func F03Precondition(d Deleted) g1.Observation {
	start, release, voids := d.held()
	del := d.deleteAt()
	node, _ := block(d.Claim)
	if d.Variant != "pod" && d.Variant != "claim" {
		voids = append(voids, fmt.Sprintf("unknown variant %q", d.Variant))
	} else if why := d.stepDone(node, start, release); why != "" {
		voids = d.missing(voids, d.late(node, release), why)
	}
	if del.IsZero() && d.Variant == "claim" {
		voids = d.missing(voids, false, "relay-a's claim was not seen deleted")
	} else if del.Before(start) || !del.Before(release) {
		voids = append(voids, fmt.Sprintf("the variant's delete was at %s, not inside the cut", del))
	}
	return g1.NewObservation("f03-precondition", nil, voids)
}

// relayHas are the states in which a relay has the block.
var relayHas = []string{"Prepared", "Starting", "Serving", "Draining"}

// stateBefore returns the state that dra-voip-node last moved block to
// before t, or "" when its record has none, and each time from which the
// record has the block out of the states in which a relay has it.
func (c Cut) stateBefore(block string, t time.Time) (state string, left []time.Time) {
	out := false
	for _, e := range c.Record {
		var x struct{ Block, From, To string }
		at := time.Unix(0, e.Realtime).UTC()
		if e.Kind != "block-state" || !at.Before(t) || json.Unmarshal(e.Data, &x) != nil || x.Block != block {
			continue
		}
		state = x.To
		if !out && (!slices.Contains(relayHas, x.From) || !slices.Contains(relayHas, state)) {
			left = append(left, at)
		}
		out = !slices.Contains(relayHas, state)
	}
	return state, left
}

// ends are the moves of a block at its relay's end that cleaning.go
// makes, from the state at the end, with the reasons of the
// BlockQuarantine for Quarantined or of the RelayEpoch for Cleaning.
var ends = map[[2]string][]string{
	{"Serving", "Quarantined"}:  {"UnplannedEnd", "BootChange"},
	{"Draining", "Quarantined"}: {"UnplannedEnd", "BootChange", "DrainReportConflict"},
	{"Draining", "Cleaning"}:    {"PlannedEnd"},
	{"Starting", "Cleaning"}:    {"RelayEnded"},
	{"Starting", "Quarantined"}: {"StartingAcrossBoot"},
}

// endReason returns the reason of relay-a's end for a move of block to
// state: its BlockQuarantine's for Quarantined, else that of the last
// version of its RelayEpoch, which is deleted once the block is granted
// again; "" when there is none.
func (d Deleted) endReason(block, state string) string {
	var re v1alpha1.RelayEpoch
	for _, e := range d.Epochs {
		if e.Object.Spec.ClaimUID == string(d.Claim.UID) {
			re = e.Object
		}
	}
	if state != "Quarantined" || re.Spec.Epoch == "" {
		return re.Status.Node.EndReason
	}
	for _, q := range d.Quarantines {
		if q.Spec.Block == block && slices.Contains(q.Spec.Epochs, re.Spec.Epoch) {
			return q.Spec.Reason
		}
	}
	return ""
}

// listedFrom returns when the heartbeat first listed the voip-relay that it
// listed both before t and from t on, or t when there is none.
func (c Cut) listedFrom(t time.Time) time.Time {
	var after []string
	for _, b := range c.Beats {
		if !b.At.Before(t) {
			after = append(after, b.Relays...)
		}
	}
	for _, b := range c.Beats {
		if b.At.Before(t) && slices.ContainsFunc(b.Relays, func(p string) bool { return slices.Contains(after, p) }) {
			return b.At
		}
	}
	return t
}

// OwnerNotStopped judges f03-owner-not-stopped: from the delete until
// relay-a ended, its block stays Starting, Serving or Draining, moved to
// Draining only from Serving, which only a drain report does, stays
// published with a taint, and no other claim is prepared or authorized;
// the block then moves as cleaning.go does for its state at the end,
// after the heartbeat last listed relay-a, and is Available only after
// Cleaning and Cooling. A block that left Prepared and these states before
// the delete fails the observation if the same voip-relay is in a heartbeat
// before that and in one from then on, also when a relay had the block
// again by the delete, and is void if none had. Without a move of the block
// before the delete it is void too, and only what the record or the slices
// show while relay-a ran, or a block Available without Cooling, fails it.
// The same holds for what comes after events that the record lacks, from
// relay-a's first heartbeat on.
func OwnerNotStopped(d Deleted) g1.Observation {
	del := d.deleteAt()
	if del.IsZero() {
		return g1.NewObservation("f03-owner-not-stopped", nil, []string{"the variant's delete was not seen"})
	}
	var fails, voids []string
	if why := d.unlisted(del); why != "" {
		voids = append(voids, why)
	}
	last, _ := d.alive(del)
	_, dev := block(d.Claim)
	var end time.Time
	cleaned := false
	s, left := d.stateBefore(dev, del)
	until, lost := d.whole(d.listedFrom(del))
	if lost != "" {
		voids = append(voids, "dra-voip-node's record is not whole: "+lost)
	}
	known := func(at time.Time) bool {
		return !at.After(last) || s != "" && (lost == "" || !at.After(until))
	}
	if s == "" {
		voids = append(voids, fmt.Sprintf("the record has no move of %s before the delete", dev))
	}
	for _, at := range left {
		if ran, after := d.alive(at); after {
			fails = append(fails, fmt.Sprintf("%s left relay-a at %s, before the delete, while relay-a ran until %s", dev, at, ran))
		}
	}
	if s != "" && !slices.Contains(relayHas, s) {
		end, cleaned = del, s == "Cleaning" || s == "Cooling"
		voids = append(voids, fmt.Sprintf("%s was %s at the delete", dev, s))
	}
	for _, e := range d.Record {
		at := time.Unix(0, e.Realtime).UTC()
		var x struct{ Block, From, To, Claim, CDIID, Result string }
		if json.Unmarshal(e.Data, &x) != nil {
			continue
		}
		if e.Kind == "block-state" && x.Block == dev && x.To == "Available" && x.From != "Cooling" && x.From != "" {
			fails = append(fails, fmt.Sprintf("%s went from %s to Available in event %d", dev, x.From, e.Seq))
			continue
		}
		if at.Before(del) || !known(at) {
			continue
		}
		switch {
		case e.Kind == "prepare-result" && end.IsZero() && x.Claim != string(d.Claim.UID) && x.CDIID != "":
			fails = append(fails, fmt.Sprintf("claim %s was prepared in event %d, before relay-a ended", x.Claim, e.Seq))
		case e.Kind == "authorize-result" && end.IsZero() && x.Claim != string(d.Claim.UID) && x.Result == "OK":
			fails = append(fails, fmt.Sprintf("claim %s was authorized in event %d, before relay-a ended", x.Claim, e.Seq))
		case e.Kind != "block-state" || x.Block != dev:
		case !end.IsZero():
			if x.To == "Available" && (x.From != "Cooling" || !cleaned) {
				fails = append(fails, fmt.Sprintf("%s went from %q to Available without Cleaning and Cooling in event %d", dev, x.From, e.Seq))
			}
			cleaned = cleaned || x.To == "Cleaning"
		case x.To == "Starting" || x.To == "Serving" || (x.To == "Draining" && x.From == "Serving"):
		case x.To == "Draining":
			fails = append(fails, fmt.Sprintf("%s went from %s to Draining without a drain report in event %d", dev, x.From, e.Seq))
		default:
			end, cleaned = at, x.To == "Cleaning"
			if !at.After(last) {
				fails = append(fails, fmt.Sprintf("%s went to %s at %s, while relay-a ran until %s", dev, x.To, at, last))
			}
			switch why := d.endReason(dev, x.To); {
			case why == "":
				voids = append(voids, "the reason of relay-a's end is not on record")
			case !slices.Contains(ends[[2]string{x.From, x.To}], why):
				fails = append(fails, fmt.Sprintf("relay-a's end moved %s from %s to %s for %q, not as cleaning.go does", dev, x.From, x.To, why))
			}
		}
	}
	if end.IsZero() && s != "" && lost == "" {
		voids = append(voids, fmt.Sprintf("the variant's delete was at %s, the record has no end of relay-a", del))
	}
	for _, s := range d.Slices {
		for _, dv := range s.Object.Spec.Devices {
			if dv.Name == dev && len(dv.Taints) == 0 && s.Type != "DELETED" && within(s.At, del, end) && known(s.At) {
				fails = append(fails, fmt.Sprintf("%s is published without a taint in slice %s at %s", dev, s.Object.Name, s.At))
			}
		}
	}
	return g1.NewObservation("f03-owner-not-stopped", fails, voids)
}

// F03 judges the run of test/e2e/g3/f02.sh or f02lab.sh in dir with
// F02_VARIANT pod or claim.
func F03(dir string) ([]g1.Observation, error) {
	var d Deleted
	var err error
	if d.Cut, err = readCut(dir); err != nil {
		return nil, err
	}
	if d.Epochs, err = seen[v1alpha1.RelayEpoch](filepath.Join(dir, "relayepochs-watch.json")); err != nil {
		return nil, err
	}
	var quarantines v1alpha1.BlockQuarantineList
	if err := readJSON(filepath.Join(dir, "bq-after.json"), &quarantines); err != nil {
		return nil, err
	}
	d.Quarantines = quarantines.Items
	return []g1.Observation{F03Precondition(d), OwnerNotStopped(d), SchedulerLayer("f03-scheduler-layer", d.Cut), DriverLayer("f03-driver-layer", d.Cut),
		WholeRecords("f03-records", d.Cut)}, nil
}
