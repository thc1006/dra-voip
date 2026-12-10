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

package g1

import (
	"encoding/json"
	"math"
	"path"
	"slices"
	"strings"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Recovery is what D07 measured on a worker whose state.db was corrupted
// or removed while dra-voip-node was off it, from then until the end of
// the variant: the blocks of its record; each version of its slices a
// watch saw (Whole when it ran throughout); the event record of
// dra-voip-node there; the record's
// conflicts before and after, -1 when not read; and the worker's
// BlockQuarantines. Setup says why the variant's setup did not hold, if
// it did not, and Restarted whether dra-voip-node started there again.
// Conflict and Kill are what the variant needs: a new conflict
// (reconcile row 9) and relay-1, which was Starting, killed (Killed).
type Recovery struct {
	Node, Setup    string
	Blocks         []string
	Slices         []resourceapi.ResourceSlice
	Whole          bool
	Record         []events.Event
	Conflicts      [2]int
	Quarantines    []v1alpha1.BlockQuarantine
	Restarted      bool
	Conflict, Kill bool
	Killed         bool
}

// FailClosed judges d07-fail-closed: no block of the record is published
// without a taint or made Available again, each is Quarantined with a
// BlockQuarantine, and the variant's conflict and kill happen.
func FailClosed(r Recovery) Observation {
	c := check{kind: "d07-fail-closed"}
	switch {
	case r.Setup != "":
		c.voidf("precondition", "%s", r.Setup)
		return c.done()
	case !r.Restarted:
		c.voidf("precondition", "dra-voip-node did not start again on %s", r.Node)
		return c.done()
	case len(r.Blocks) == 0 || !r.Whole || r.Conflicts[0] < 0 || r.Conflicts[1] < 0:
		c.voidf("observation-requirement", "%d blocks, slice watch whole %t, conflicts %v", len(r.Blocks), r.Whole, r.Conflicts)
	}
	for _, s := range r.Slices {
		for _, d := range s.Spec.Devices {
			if slices.Contains(r.Blocks, d.Name) && len(d.Taints) == 0 {
				c.fail("%s is published without a taint in slice %s at resourceVersion %s", d.Name, s.Name, s.ResourceVersion)
			}
		}
	}
	quarantined := map[string]bool{}
	for _, e := range r.Record {
		var d struct{ Block, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || !slices.Contains(r.Blocks, d.Block) {
			continue
		}
		if d.To == "Available" {
			c.fail("%s was Available again in event %d", d.Block, e.Seq)
		}
		quarantined[d.Block] = quarantined[d.Block] || d.To == "Quarantined"
	}
	for _, b := range r.Blocks {
		if !slices.ContainsFunc(r.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == r.Node && q.Spec.Block == b }) {
			c.fail("%s on %s has no BlockQuarantine", b, r.Node)
		}
		switch {
		case quarantined[b]:
		case len(r.Record) == 0:
			c.voidf("observation-requirement", "dra-voip-node on %s recorded no events", r.Node)
		default:
			c.fail("%s was not Quarantined in %d events", b, len(r.Record))
		}
	}
	if r.Conflict && min(r.Conflicts[0], r.Conflicts[1]) >= 0 && r.Conflicts[1] != r.Conflicts[0]+1 {
		c.fail("the record's conflicts went from %d to %d, not up by one", r.Conflicts[0], r.Conflicts[1])
	}
	if r.Kill && !r.Killed {
		c.fail("relay-1, which was Starting, was not killed")
	}
	return c.done()
}

// d07Unmeasured returns, void, the observations of D07's file variant
// that no step measures yet.
func d07Unmeasured(variant string) []Observation {
	kinds := []string{"d07-transfer-exit"}
	if variant == "corrupt" {
		kinds = append(kinds, "d07-unprepare-after-corrupt")
	}
	var obs []Observation
	for _, k := range kinds {
		c := check{kind: k}
		c.voidf("observation-requirement", "no step measures it yet")
		obs = append(obs, c.done())
	}
	return obs
}

// Archived is what D07's corrupt variant found after dra-voip-node came
// back: the SHA-256 of the corrupted state.db, the files under the state
// directory's archive and those under the CDI and claims directories with
// their SHA-256 by path, the values of state.db then (nil when it does
// not open), relay-1's claim UID and the messages of the cluster's
// Events.
type Archived struct {
	Corrupted      string
	Archive, Files map[string]string
	State          map[string][]byte
	Claim          string
	Messages       []string
}

// archiveDir is where dra-voip-node keeps what it archives.
const archiveDir = "/var/lib/dra-voip/archive/"

// RecoveryEvidence judges d07-recovery-evidence: the corrupted file is in
// the archive, the new state.db has an archive marker, an Event names
// the archive, and relay-1's CDI spec and config directory moved there.
func RecoveryEvidence(a Archived) Observation {
	c := check{kind: "d07-recovery-evidence"}
	if a.Corrupted == "" || a.Archive == nil || a.Files == nil || a.Claim == "" {
		c.voidf("observation-requirement", "corrupted file hash %q, archive read %t, claim files read %t, claim %q",
			a.Corrupted, a.Archive != nil, a.Files != nil, a.Claim)
		return c.done()
	}
	var archived, spec bool
	for p, sum := range a.Archive {
		archived = archived || sum == a.Corrupted
		spec = spec || path.Base(p) == files.CDIFileName(a.Claim)
	}
	if !archived {
		c.fail("no file under %s has the corrupted state.db's SHA-256 %s", archiveDir, a.Corrupted)
	}
	marker := false
	for k := range a.State {
		marker = marker || strings.HasPrefix(k, "markers ")
	}
	if !marker {
		c.fail("state.db has no archive marker (%d values)", len(a.State))
	}
	if !slices.ContainsFunc(a.Messages, func(m string) bool { return strings.Contains(m, archiveDir) }) {
		c.fail("no Event names %s", archiveDir)
	}
	config := path.Join(files.ClaimsDir, a.Claim) + "/"
	for p := range a.Files {
		if p == path.Join(files.CDIDir, files.CDIFileName(a.Claim)) || strings.HasPrefix(p, config) {
			c.fail("%s is still there", p)
		}
	}
	if !spec {
		c.fail("relay-1's CDI spec is not under %s", archiveDir)
	}
	return c.done()
}

// OldClaim is what D07's corrupt variant saw of relay-1's claim UID
// after relay-1's Pod, which the SIGKILL ended, was deleted: whether the
// Pod was gone within 120 s, kubelet's journal on the worker and the
// event record of dra-voip-node there.
type OldClaim struct {
	UID     string
	Gone    bool
	Journal string
	Record  []events.Event
}

// UnprepareAfterCorrupt judges d07-unprepare-after-corrupt: kubelet's
// Unprepare of the claim succeeds, in its journal and in the record, and
// the Pod does not stay Terminating.
func UnprepareAfterCorrupt(o OldClaim) Observation {
	c := check{kind: "d07-unprepare-after-corrupt"}
	if o.UID == "" || o.Journal == "" || len(o.Record) == 0 {
		c.voidf("observation-requirement", "claim %q, a journal of %d bytes, %d events", o.UID, len(o.Journal), len(o.Record))
		return c.done()
	}
	if !o.Gone {
		c.fail("relay-1's Pod was still there 120 s after its delete")
	}
	if done, _, _ := kubeletLines(o.Journal, `"Done calling NodeUnprepareResources rpc"`, `key:\"`+o.UID+`\"  value:{}`, "err=null"); len(done) == 0 {
		c.fail("kubelet's journal has no Unprepare of claim %s that succeeded", o.UID)
	}
	if !slices.ContainsFunc(o.Record, func(e events.Event) bool {
		var d struct{ Claim, Error string }
		return e.Kind == "unprepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == o.UID && d.Error == ""
	}) {
		c.fail("dra-voip-node recorded no Unprepare of claim %s without an error", o.UID)
	}
	return c.done()
}

// StaleHolder judges d07-stale-holder-kept from the event record of
// dra-voip-node after it came back: relay-1's claim old was force-deleted
// while dra-voip-node was away, and claim taker was then given its block.
// Each Prepare of taker is refused by item 3 or 4 until kubelet's
// Unprepare of old succeeds, and the block is not Available before that:
// it keeps its holder. An ended relay still takes it through Cleaning and
// Cooling.
func StaleHolder(record []events.Event, block, old, taker string) Observation {
	c := check{kind: "d07-stale-holder-kept"}
	released := uint64(math.MaxUint64)
	for i, e := range record {
		var d struct{ Claim, Error string }
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d is missing from the record", i+1)
			return c.done()
		}
		if e.Kind == "unprepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == old && d.Error == "" {
			released = min(released, e.Seq)
		}
	}
	refused := 0
	for _, e := range record {
		if e.Seq > released {
			break
		}
		var d struct{ Block, To, Claim, CDIID, Error string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.Block == block && d.To == "Available":
			c.fail("%s was Available in event %d, before kubelet's Unprepare of %s", block, e.Seq, old)
		case e.Kind != "prepare-result" || d.Claim != taker:
		case d.CDIID != "":
			c.fail("claim %s was prepared in event %d, before kubelet's Unprepare of %s", taker, e.Seq, old)
		case !strings.Contains(d.Error, refusals[0]) && !strings.Contains(d.Error, refusals[1]):
			c.voidf("observation-requirement", "claim %s was refused in event %d by none of items 3 and 4: %q", taker, e.Seq, d.Error)
		default:
			refused++
		}
	}
	if refused == 0 && len(c.fails) == 0 {
		c.voidf("observation-requirement", "no Prepare of claim %s before kubelet's Unprepare of %s, in %d events", taker, old, len(record))
	}
	return c.done()
}
