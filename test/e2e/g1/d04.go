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
	"path"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
)

// Faulted is what D04 measured for relay-1's claim UID on a node where
// fault point Point did Action once and prepare/before-commit paused the
// Prepare: how often the node's fault-hits.log has each (Hits, Pauses),
// its event record, the number of kubelet's FailedPrepareDynamicResources
// events of the Pod, what the node held while paused and once relay-1
// was Ready, the number of the Pod's containers on the node while
// paused, and the CDI ID kubelet's checkpoint, read at Last after relay-1
// was Ready, holds for the claim, unless it was not read whole (Unread).
type Faulted struct {
	UID, Point, Action string
	Hits, Pauses       int
	Record             []events.Event
	Failed             int
	Paused, After      Held
	Containers         int
	Checkpoint         string
	Unread             bool
	Last               time.Time
}

// FilesFirst judges d04-no-early-success, d04-final-cdi and
// d04-commit-after-files: the Prepare that met the fault failed, kubelet
// saw it and made no container before the commit; every Prepare that
// succeeded gave the claim's own CDI ID, and its files have the hashes
// its block's record holds; and while the commit was paused the files
// already had the hashes of the grant intent and the block was not
// Prepared for the claim. A fault point not hit voids all three, a first
// error that does not name the fault voids the first, and a record that
// shows no Prepare that succeeded and ends before Last voids the second, as
// does a checkpoint not read whole.
func FilesFirst(f Faulted) []Observation {
	early, final, order := check{kind: "d04-no-early-success"}, check{kind: "d04-final-cdi"}, check{kind: "d04-commit-after-files"}
	all := []*check{&early, &final, &order}
	done := func() []Observation { return []Observation{early.done(), final.done(), order.done()} }
	if f.Hits == 0 || f.Pauses == 0 {
		for _, c := range all {
			c.voidf("observation-requirement", "fault-hits.log has %s %s %d times and %s pause %d times", f.Point, f.Action, f.Hits, fault.PrepareBeforeCommit, f.Pauses)
		}
		return done()
	}
	answers := func(record []events.Event) (ids, errs []string) {
		for _, e := range record {
			var d struct{ Claim, CDIID, Error string }
			if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == f.UID {
				ids, errs = append(ids, d.CDIID), append(errs, d.Error)
			}
		}
		return ids, errs
	}
	// An answer after a gap may not be the first.
	before, whole := early.untilGap(f.Record, ofClaim(f.UID))
	final.untilGap(f.Record, ofClaim(f.UID))
	first, errs := answers(before)
	results, _ := answers(f.Record)
	want := files.CDIID(f.UID)
	cause := "fault at " + f.Point + ":"
	if f.Action == "corrupt" {
		cause = "read back SHA-256"
	}
	switch {
	case len(first) > 0 && first[0] != "":
		early.fail("the first Prepare of claim %s gave %s while %s did %s", f.UID, first[0], f.Point, f.Action)
	case len(first) == 0 || f.Failed == 0:
		early.voidf("observation-requirement", "%d Prepares of claim %s answered, %d failed for kubelet", len(results), f.UID, f.Failed)
	case !strings.Contains(errs[0], cause):
		early.voidf("observation-requirement", "the first Prepare of claim %s failed with %q, which does not have %q", f.UID, errs[0], cause)
	}
	if f.Containers > 0 {
		early.fail("the Pod had %d containers while the commit of claim %s was paused", f.Containers, f.UID)
	}
	other := func(id string) bool { return id != "" && id != want }
	got := slices.Contains(results, want)
	ended := got || whole && final.covers(f.Record, f.Last)
	if slices.ContainsFunc(append(results, f.Checkpoint), other) || ended && (!got || f.Checkpoint == "" && !f.Unread) {
		final.fail("claim %s was prepared as %q, and kubelet's checkpoint holds %q, not %s", f.UID, results, f.Checkpoint, want)
	}
	if f.Unread {
		final.voidf("observation-requirement", "kubelet's DRA checkpoint was not read whole")
	}
	spec, config := path.Join(files.CDIDir, files.CDIFileName(f.UID)), path.Join(files.ClaimsDir, f.UID, files.EndpointName)
	block := f.After.Blocks[f.After.Granted[f.UID].Block]
	if block.CDISHA256 == "" || block.EndpointSHA256 == "" || f.After.Files[spec] != block.CDISHA256 || f.After.Files[config] != block.EndpointSHA256 {
		final.fail("spec %s and %s are %q and %q, the block's record has %q and %q", spec, config,
			f.After.Files[spec], f.After.Files[config], block.CDISHA256, block.EndpointSHA256)
	}
	in, ok := f.Paused.Grants[f.UID]
	if !ok || in.CDISHA256 == "" || in.EndpointSHA256 == "" {
		order.voidf("observation-requirement", "no grant intent of claim %s with both hashes was open while the commit was paused", f.UID)
		return done()
	}
	if f.Paused.Files[spec] != in.CDISHA256 || f.Paused.Files[config] != in.EndpointSHA256 {
		order.fail("while the commit was paused spec %s and %s were %q and %q, the grant intent has %q and %q", spec, config,
			f.Paused.Files[spec], f.Paused.Files[config], in.CDISHA256, in.EndpointSHA256)
	}
	if b := f.Paused.Blocks[in.Body.Block]; b.ClaimUID == f.UID && b.State == "Prepared" {
		order.fail("block %s was Prepared for claim %s before the commit", in.Body.Block, f.UID)
	}
	return done()
}
