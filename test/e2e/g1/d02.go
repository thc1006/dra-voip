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
	"cmp"
	"encoding/json"
	"path"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
)

// Renamed is what D02's sequential variant measured on the node: the UID
// of the claim ep before it was deleted (Old) and after it was made again
// (New), what the node held once the new claim's relay was Ready, and the
// node's event record. Unseen is why the old claim and its spec were not
// seen gone; Left is what was still there 300 s after the claim's delete,
// and there is then no new claim. Last is when the wait last looked for
// them; the spec is looked for once more after the record.
type Renamed struct {
	Old, New string
	After    Held
	Record   []events.Event
	Unseen   error
	Left     string
	Last     time.Time
}

// NoInherit judges d02-no-inherit: the old claim was unprepared, and the
// new one got its own CDI ID, spec, config directory and epoch, while
// the old UID is revoked and its spec and config directory are gone.
func NoInherit(r Renamed) Observation {
	c := check{kind: "d02-no-inherit"}
	if r.Unseen != nil {
		c.voidf("observation-requirement", "claim %s and its spec were not seen gone: %v", r.Old, r.Unseen)
		return c.done()
	}
	if r.Old == "" || r.New == "" && r.Left == "" || r.Old == r.New {
		c.voidf("environment-assumption", "claim ep was %q, then %q: not a new UID", r.Old, r.New)
		return c.done()
	}
	cdi, epoch := map[string]string{}, map[string]string{}
	var unprepared bool
	var failed string
	for i, e := range r.Record {
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d is missing from the record", i+1)
			return c.done()
		}
		var d struct{ Claim, CDIID, Error, Result, Epoch string }
		if json.Unmarshal(e.Data, &d) != nil || d.Claim != r.Old && d.Claim != r.New {
			continue
		}
		switch {
		case e.Kind == "prepare-result" && d.CDIID != "" && cdi[d.Claim] == "":
			cdi[d.Claim] = d.CDIID
		case e.Kind == "authorize-result" && d.Result == "OK" && epoch[d.Claim] == "":
			epoch[d.Claim] = d.Epoch
		case e.Kind == "unprepare-result" && d.Claim == r.Old:
			unprepared, failed = unprepared || d.Error == "", cmp.Or(d.Error, failed)
		}
	}
	switch {
	case !unprepared && failed != "":
		if c.covers(r.Record, r.Last) {
			c.fail("no Unprepare of claim %s succeeded, the last got %q", r.Old, failed)
		}
		return c.done()
	case unprepared && r.Left == path.Join(files.CDIDir, files.CDIFileName(r.Old)):
		c.fail("%s was left 300 s after the delete of claim %s, whose Unprepare succeeded", r.Left, r.Old)
		return c.done()
	case r.Left != "":
		c.voidf("environment-assumption", "%s was still there 300 s after the delete of claim %s", r.Left, r.Old)
		return c.done()
	}
	if !unprepared || cdi[r.Old] == "" || cdi[r.New] == "" || epoch[r.Old] == "" || epoch[r.New] == "" {
		c.voidf("observation-requirement", "the record lacks an Unprepare of %s, a Prepare or an epoch of each UID: CDI IDs %v, epochs %v",
			r.Old, cdi, epoch)
		return c.done()
	}
	if cdi[r.New] != files.CDIID(r.New) {
		c.fail("claim %s got CDI ID %s, the old claim %s had %s", r.New, cdi[r.New], r.Old, cdi[r.Old])
	}
	if epoch[r.New] == epoch[r.Old] {
		c.fail("claim %s got epoch %s, which the old claim had", r.New, epoch[r.New])
	}
	for _, uid := range []string{r.Old, r.New} {
		spec, config := path.Join(files.CDIDir, files.CDIFileName(uid)), path.Join(files.ClaimsDir, uid, files.EndpointName)
		if _, ok := r.After.Files[spec]; ok != (uid == r.New) {
			c.fail("spec %s is there: %v", spec, ok)
		}
		if _, ok := r.After.Files[config]; ok != (uid == r.New) {
			c.fail("%s is there: %v", config, ok)
		}
	}
	if _, ok := r.After.Revoked[r.Old]; !ok {
		c.fail("the old claim %s is not in claims.revoked", r.Old)
	}
	return c.done()
}

// Forced is what D02's forced-allocation variant measured on the node:
// relay-1's claim Old on Block, the claim New of the Pod made on that
// node while relay-1 ran, the device New's allocation was written to,
// the node's event record, kubelet's messages of the new Pod's failed
// Prepares, and samples of the node.
type Forced struct {
	Old, New, Block, Written string
	Record                   []events.Event
	Kubelet                  []string
	Samples                  []Sample
}

// Sample is what a node held, measured by At, in Unix ns.
type Sample struct {
	At int64
	Held
}

// returnTime is how long after its Unprepare a block that is still away
// fails: node.CoolingTime, which builds only on Linux, and 30 s more. In
// kind runs it came back after 24 to 40 s.
const returnTime = 60 * time.Second

// RejectUntilAvailable judges d02-reject-until-available: every Prepare
// of New is refused by item 3 or 4 until Block is Available again after
// relay-1's Unprepare, the one that succeeds gives New's own CDI ID, and
// no sample from before then shows New's spec, config directory, hold or
// grant intent; in a record without that event, a sample after its end is
// not judged. Block never Available again fails it, if the record goes on
// to the last sample and Old's Unprepare was answered returnTime before it.
// The allocation on another device, Block Available before New's first
// Prepare, no answered Unprepare of Old, no Prepare of New that succeeds,
// another refusal, or kubelet's messages naming neither reason, voids it.
func RejectUntilAvailable(f Forced) Observation {
	c := check{kind: "d02-reject-until-available"}
	if f.Written != f.Block {
		c.voidf("environment-assumption", "claim %s was allocated %q, not relay-1's block %s", f.New, f.Written, f.Block)
		return c.done()
	}
	var released, tried, prepared bool
	var answered, available int64
	var failed string
	for i, e := range f.Record {
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d is missing from the record", i+1)
			return c.done()
		}
		var d struct{ Block, To, Claim, CDIID, Error string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "unprepare-result" && d.Claim == f.Old:
			// The first answer, or the first success after errors.
			if answered == 0 || d.Error == "" && !released {
				answered = e.Realtime
			}
			released, failed = released || d.Error == "", cmp.Or(d.Error, failed)
		case e.Kind == "block-state" && d.Block == f.Block && d.To == "Available" && released && available == 0:
			available = e.Realtime
			if !tried {
				c.voidf("environment-assumption", "%s was Available again in event %d, before a Prepare of claim %s", f.Block, e.Seq, f.New)
			}
		case e.Kind != "prepare-result" || d.Claim != f.New || prepared:
		case d.CDIID != "":
			prepared = true
			if available == 0 {
				c.fail("claim %s was prepared in event %d, before %s was Available again", f.New, e.Seq, f.Block)
			}
			if d.CDIID != files.CDIID(f.New) {
				c.fail("claim %s was prepared as %s", f.New, d.CDIID)
			}
		case !refusal(d.Error):
			c.voidf("observation-requirement", "claim %s was refused in event %d by none of items 3 and 4: %q", f.New, e.Seq, d.Error)
		default:
			tried = true
		}
	}
	var last time.Time
	if n := len(f.Samples); n > 0 {
		last = time.Unix(0, f.Samples[n-1].At)
	}
	until := available
	if n := len(f.Record); n > 0 && available == 0 {
		until = f.Record[n-1].Realtime + 1
	}
	switch since := last.Sub(time.Unix(0, answered)); {
	case available != 0:
	case answered == 0:
		c.voidf("observation-requirement", "dra-voip-node recorded no answered Unprepare of claim %s", f.Old)
	case !c.covers(f.Record, last): // void already
	case since < returnTime:
		c.voidf("observation-requirement", "claim %s was unprepared %s before the last sample, and %s has %s to be Available again", f.Old, since, f.Block, returnTime)
	case released:
		c.fail("%s was not Available again %s after the Unprepare of claim %s", f.Block, since, f.Old)
	default:
		c.fail("%s was not Available again: no Unprepare of claim %s succeeded, the last got %q", f.Block, f.Old, failed)
	}
	if !prepared {
		c.voidf("observation-requirement", "no Prepare of claim %s succeeded", f.New)
	}
	if !slices.ContainsFunc(f.Kubelet, refusal) {
		c.voidf("observation-requirement", "kubelet's failed Prepares of claim %s name neither reason: %q", f.New, f.Kubelet)
	}
	spec, config := path.Join(files.CDIDir, files.CDIFileName(f.New)), path.Join(files.ClaimsDir, f.New, files.EndpointName)
	var sampled int
	for _, s := range f.Samples {
		if s.At >= until {
			continue
		}
		sampled++
		_, hasSpec := s.Files[spec]
		_, hasConfig := s.Files[config]
		_, hasGrant := s.Grants[f.New]
		if hasSpec || hasConfig || s.Blocks[f.Block].ClaimUID == f.New || hasGrant {
			c.fail("at %d claim %s had spec %v, config %v, hold of %s %v, grant intent %v before %s was Available again",
				s.At, f.New, hasSpec, hasConfig, f.Block, s.Blocks[f.Block].ClaimUID == f.New, hasGrant, f.Block)
		}
	}
	if sampled == 0 {
		c.voidf("observation-requirement", "no sample of the node before %s was Available again", f.Block)
	}
	return c.done()
}
