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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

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

// killAfter is how long after dra-voip-node records a block Quarantined
// its relay may still run: the record can come before the kill.
const killAfter = time.Second

// leaving is when a block left the states in which a relay has it, and
// from when its relay must have ended.
type leaving struct{ at, ended time.Time }

// leaves returns the leaving of a move to state to at at.
func leaves(to string, at time.Time) leaving {
	if to == "Quarantined" {
		return leaving{at, at.Add(killAfter)}
	}
	return leaving{at, at}
}

// stateBefore returns the state that dra-voip-node last moved block to
// before t, or "" when its record has none, and each leaving of the block.
func (c Cut) stateBefore(block string, t time.Time) (state string, left []leaving) {
	out := false
	for _, e := range c.Record {
		var x struct{ Block, From, To string }
		at := time.Unix(0, e.Realtime).UTC()
		if e.Kind != "block-state" || !at.Before(t) || json.Unmarshal(e.Data, &x) != nil || x.Block != block {
			continue
		}
		state = x.To
		if !out && (!slices.Contains(relayHas, x.From) || !slices.Contains(relayHas, state)) {
			left = append(left, leaves(state, at))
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

// endBy is how long dra-voip-node has to record relay-a's end.
const endBy = 10 * time.Minute

// unended says what the run lacks to show that relay-a's end was not on
// record by endBy after from, or nothing when it shows it.
func (c Cut) unended(from time.Time) []string {
	node, _ := block(c.Claim)
	by := from.Add(endBy)
	var lacks []string
	switch at := c.Steps["collect"]; {
	case at.IsZero():
		lacks = append(lacks, "the driver did not mark when it read the log of dra-voip-node")
	case at.Before(by) && c.Variant == "pod":
		lacks = append(lacks, fmt.Sprintf("the pod variant does not wait until %s for it", by))
	case at.Before(by):
		lacks = append(lacks, fmt.Sprintf("the log of dra-voip-node was read at %s, not after %s", at, by))
	}
	if !c.Whole {
		lacks = append(lacks, "a watch did not run throughout")
	}
	if !c.nodeRan(from, by) {
		lacks = append(lacks, fmt.Sprintf("dra-voip-node was not seen running from %s to %s", from, by))
	}
	if !readyThrough(c.Nodes, node, from, by) {
		lacks = append(lacks, fmt.Sprintf("%s was not Ready from %s to %s", node, from, by))
	}
	return lacks
}

// endFrom returns from when dra-voip-node has endBy to record relay-a's
// end: the first heartbeat after last, or the first Ready of the Node after
// the cut's release if that came later. twice is whether that heartbeat and
// the next have the PIDs and came at most 10 s apart.
func (c Cut) endFrom(last time.Time) (from time.Time, twice bool) {
	after := c.Beats[slices.IndexFunc(c.Beats, func(b Beat) bool { return b.At.After(last) }):]
	from = after[0].At
	twice = len(after) > 1 && !after[0].Failed && !after[1].Failed && after[1].At.Sub(from) <= 10*time.Second
	node, _ := block(c.Claim)
	_, release, _ := span(c.Injections)
	ready := slices.IndexFunc(c.Nodes, func(n Seen[corev1.Node]) bool {
		return n.Object.Name == node && n.At.After(release) && g1.NodeReady(n.Object)
	})
	if ready >= 0 && c.Nodes[ready].At.After(from) {
		from = c.Nodes[ready].At
	}
	return from, twice
}

// prepared returns when dra-voip-node last granted relay-a's claim, or a
// zero time when its record has no grant.
func (c Cut) prepared() (at time.Time) {
	for _, e := range c.Record {
		var p prepareResult
		if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &p) == nil && p.Claim == string(c.Claim.UID) && p.CDIID != "" {
			at = time.Unix(0, e.Realtime).UTC()
		}
	}
	return at
}

// OwnerNotStopped judges f03-owner-not-stopped: from the delete until
// relay-a ended, its block stays Starting, Serving or Draining, moved to
// Draining only from Serving, which only a drain report does, stays
// published with a taint, and no other claim is prepared or authorized;
// the block then moves as cleaning.go does for its state at the end,
// after the heartbeat last listed relay-a, and is Available only after
// Cleaning and Cooling. A block that left Prepared and these states before
// the delete fails the observation if the same voip-relay is in a heartbeat
// before that and in one from then on, or for Quarantined from killAfter
// later, also when a relay had the block again by the delete. It is void if
// none had, or if relay-a's claim was not prepared after the block left.
// Without a move of the block before the delete it is void too, and only
// what the record or the slices show while relay-a ran, or a block
// Available without Cooling, fails it. The same holds for what comes after
// events that the record lacks, from relay-a's first heartbeat on. An end
// that is not on record by endBy after endFrom fails it too, or voids it
// for what unended says.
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
	prepared := d.prepared()
	for _, l := range left {
		if ran, after := d.alive(l.ended); after {
			fails = append(fails, fmt.Sprintf("%s left relay-a at %s, before the delete, while relay-a ran until %s", dev, l.at, ran))
		} else if prepared.IsZero() || l.at.After(prepared) {
			voids = append(voids, fmt.Sprintf("%s left relay-a at %s, before the delete", dev, l.at))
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
			if !leaves(x.To, at).ended.After(last) {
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
	if s != "" && lost == "" && d.unlisted(del) == "" {
		from, twice := d.endFrom(last)
		lacks := d.unended(from)
		if !twice {
			lacks = append(lacks, "only one heartbeat in a row has the PIDs without relay-a's voip-relay")
		}
		switch late := end.IsZero() || end.After(from.Add(endBy)); {
		case late && len(lacks) == 0:
			fails = append(fails, fmt.Sprintf("relay-a's end was not on record at %s, %s after it stopped or worker-a was Ready again", from.Add(endBy), endBy))
		case late:
			voids = append(voids, fmt.Sprintf("the record has no end of relay-a from %s to %s, and %s", from, from.Add(endBy), strings.Join(lacks, ", ")))
		}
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
