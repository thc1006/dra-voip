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

package x04

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// RefuseLayers judges x04-refuse-layers: while A's claim held its block,
// the API never showed the block allocated to another claim, no
// AuthorizeStart of the claim New of handover.json succeeded before the
// block was Available again, and the node never granted that block or one
// that the watch shows of New from a state other than Available. A watch
// of the claims that did not run to the end or never showed A's claim with
// the block, or a record that lost an event before the block was
// Available, never shows that, or for which turnOf or unlogged has a
// doubt, voids it, as does a start for which tooEarly finds no proof. In
// stale-sender an
// event past row 20 of the process that logged the block's first Cleaning
// does instead, if the watch shows New as relay C's. In refuse, whose
// driver writes such an allocation for New, that one must be there and
// does not fail it, and refusals judges the node too.
func RefuseLayers(dir, variant string) (g1.Observation, error) {
	const kind = "x04-refuse-layers"
	var h struct{ Block, Old, New string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return g1.Observation{}, err
	}
	if h.Block == "" || h.Old == "" {
		return g1.Observation{}, fmt.Errorf("handover.json names no block or no claim of A")
	}
	steps, err := Steps(variant)
	if err != nil {
		return g1.Observation{}, err
	}
	var fails, voids []string
	if h.New == "" {
		voids = append(voids, "handover.json names no claim of the relay after A")
	}
	record, err := workerRecord(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	fails = badGrants(record, h.Block)
	for _, b := range blocksOf(dir, h.New) {
		if b != h.Block {
			fails = append(fails, badGrants(record, b)...)
		}
	}
	held, shared, err := allocated(dir, h.Block, h.Old)
	if err != nil {
		voids = append(voids, fmt.Sprintf("the watch of the claims is not whole: %v", g0a.MaskText(dir, err.Error())))
	}
	if !held {
		voids = append(voids, fmt.Sprintf("the watch never showed A's claim with %s", h.Block))
	}
	injected := slices.Contains(steps, "refuse")
	if injected && h.New == "" {
		return g1.NewObservation(kind, fails, voids), nil // a claim there may be the driver's
	}
	if injected && !slices.Contains(shared, h.New) {
		voids = append(voids, fmt.Sprintf("the allocation of %s to claim %s was not written while A's claim held it", h.Block, h.New))
	}
	for _, c := range shared {
		if !injected || c != h.New {
			fails = append(fails, fmt.Sprintf("claim %s was allocated %s while A's claim held it", c, h.Block))
		}
	}

	turn, doubt := turnOf(record, h.Block, h.Old)
	if doubt = cmp.Or(doubt, unlogged(turn, h.Block)); doubt != "" {
		voids = append(voids, doubt)
	}
	_, _, until := afterCleaning(turn, h.Block)
	if until == 0 {
		until = math.MaxInt64 // no start may succeed
	}
	// The lost event may be the block's Available.
	if complete, lost := g1.Whole(record); complete < until {
		until = complete
		voids = append(voids, fmt.Sprintf("an AuthorizeStart of claim %s may be missing: %s", h.New, lost))
	} else if until == math.MaxInt64 && variant != "stale-sender" {
		voids = append(voids, fmt.Sprintf("the record never showed %s Available again", h.Block))
	} else if until == math.MaxInt64 {
		// In stale-sender the wait ends with row 20.
		end, holes := waits(dir, h.New)
		if voids = append(voids, holes...); !time.Unix(0, lastOfCleaner(turn, h.Block).Realtime).After(end) {
			voids = append(voids, fmt.Sprintf("the process that logged Cleaning has no event later than %s, when the wait of claim %s ended", end.Format(time.RFC3339Nano), h.New))
		}
	}
	for _, e := range record {
		var d struct{ Claim, Result string }
		if e.Kind == "authorize-result" && e.Boottime <= until && json.Unmarshal(e.Data, &d) == nil && d.Claim == h.New && d.Result == "OK" {
			f, v := tooEarly(record, h.Block, h.Old, e.Boottime, fmt.Sprintf("claim %s was authorized in event %d of process %s, before %s was Available again", h.New, e.Seq, e.Process, h.Block))
			fails, voids = append(fails, f...), append(voids, v...)
		}
	}
	if injected {
		f, v := refusals(dir, record, h.Block, h.Old, h.New, until)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return g1.NewObservation(kind, fails, voids), nil
}

// tooEarly returns what, which was seen at boottime at, as a fail if the
// log of one process that ran by then shows that block was not free.
// Either it had logged holder's Prepare or a state of notFree, with no
// Available since, and has an event at that time or later, or the next
// state it logs, with no event lost before it, is Available or came from
// one of notFree. The node runs one process at a time, so no other can
// have made block Available in between. Otherwise it returns what as a
// void.
func tooEarly(record []events.Event, block, holder string, at int64, what string) (fails, voids []string) {
	ran, held, seq := map[string]bool{}, map[string]bool{}, map[string]uint64{} // by process
	for _, e := range record {
		var d struct{ Block, From, To, Claim, CDIID string }
		_ = json.Unmarshal(e.Data, &d) // any event shows that its process ran
		moved := e.Kind == "block-state" && d.Block == block
		if e.Boottime <= at {
			ran[e.Process] = true
			if moved && slices.Contains(notFree, d.To) || e.Kind == "prepare-result" && d.Claim == holder && d.CDIID != "" {
				held[e.Process] = true
			}
		} else if e.Seq != seq[e.Process]+1 {
			delete(ran, e.Process)
		}
		seq[e.Process] = e.Seq
		if e.Boottime >= at && (held[e.Process] || ran[e.Process] && moved && (d.To == "Available" || slices.Contains(notFree, d.From))) {
			return []string{what}, nil
		}
		if moved && d.To == "Available" {
			delete(held, e.Process)
		}
		if moved && e.Boottime >= at {
			delete(ran, e.Process) // only the next state counts
		}
	}
	return nil, []string{what + fmt.Sprintf(", but the log of a process %s that made %s Available may be missing", beside(record, at), block)}
}

// badGrants returns each grant of block in record from a state other than
// Available, and each move from a state after its relay's end to one in
// which a relay has it. Such an event is proof by itself, whatever else is
// missing.
func badGrants(record []events.Event, block string) (fails []string) {
	for _, e := range record {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		ended := slices.Contains([]string{"Cleaning", "Cooling", "Quarantined"}, d.From)
		if d.To == "Prepared" && d.From != "Available" && d.From != "" || ended && slices.Contains(inUse, d.To) {
			fails = append(fails, fmt.Sprintf("%s went from %s to %s in event %d of process %s", block, d.From, d.To, e.Seq, e.Process))
		}
	}
	return fails
}

// notFree are states in which no claim may take a block.
var notFree = []string{"Draining", "Cleaning", "Cooling", "Quarantined"}

// beside says where record would lack a process that ran before boottime
// at: before the process that was running then or, if record shows none,
// after the last one before it. With none before it, that is before the
// first.
func beside(record []events.Event, at int64) string {
	last := ""
	for _, e := range record {
		if e.Boottime <= at {
			last = e.Process
		}
		if e.Boottime >= at && (last == "" || last == e.Process) {
			return "before process " + e.Process
		}
	}
	return "after process " + last
}

// samples are what the driver keeps of worker-a, in rows refuse and 12.
var samples = []string{"held", "cleaning"}

// refusals judges the Prepares of claim up to boottime until, when block
// was Available again or an event was lost: each was refused because
// block was held or not Available, and no sample from before then shows a
// CDI spec, config directory, hold or grant intent of claim. The driver
// reads a sample between its boottimes from and boottime. No Prepare,
// another refusal, one of samples that is missing, a sample that cannot
// be read or none begun after the first refusal voids it.
func refusals(dir string, record []events.Event, block, holder, claim string, until int64) (fails, voids []string) {
	early := func(at int64, what string) {
		f, v := tooEarly(record, block, holder, at, what)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	refused := int64(math.MaxInt64) // boottime of the first
	for _, e := range record {
		var d struct{ Claim, CDIID, Error string }
		if e.Kind != "prepare-result" || e.Boottime > until || json.Unmarshal(e.Data, &d) != nil || d.Claim != claim {
			continue
		}
		switch {
		case d.CDIID != "":
			early(e.Boottime, fmt.Sprintf("claim %s was prepared in event %d of process %s, before %s was Available again", claim, e.Seq, e.Process, block))
		case strings.Contains(d.Error, "BlockHeld: ") || strings.Contains(d.Error, "BlockNotAvailable: "):
			refused = min(refused, e.Boottime)
		default:
			voids = append(voids, fmt.Sprintf("claim %s, with the allocation %s, was refused in event %d of process %s for another reason: %q", claim, written(dir, claim), e.Seq, e.Process, d.Error))
		}
	}
	if refused == math.MaxInt64 {
		voids = append(voids, fmt.Sprintf("no Prepare of claim %s was refused before %s was Available again", claim, block))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "refused", "*.json")) // the pattern is valid
	whole := 0
	for _, f := range files {
		var s struct {
			From, Boottime int64
			Spec, Config   bool
		}
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		err := g2.ReadJSON(filepath.Dir(f), filepath.Base(f), &s)
		if err == nil && s.Boottime == 0 {
			err = errors.New("it has no boottime")
		}
		if err == nil && s.Boottime >= until {
			continue
		}
		var held, granted bool
		if err == nil {
			held, granted, err = holds(strings.TrimSuffix(f, ".json")+".db", block, claim)
		}
		if err != nil {
			voids = append(voids, fmt.Sprintf("sample %s is not whole: %v", name, g0a.MaskText(dir, err.Error())))
		} else if s.From > refused {
			whole++
		}
		if s.Spec || s.Config || held || granted {
			early(s.Boottime, fmt.Sprintf("sample %s shows of claim %s: spec %v, config %v, hold %v, grant intent %v", name, claim, s.Spec, s.Config, held, granted))
		}
	}
	for _, name := range samples {
		if _, err := os.Stat(filepath.Join(dir, "refused", name+".json")); err != nil {
			voids = append(voids, fmt.Sprintf("sample %s was not kept: %v", name, g0a.MaskText(dir, err.Error())))
		}
	}
	if whole == 0 {
		voids = append(voids, fmt.Sprintf("no whole sample of worker-a begun after the first refusal and before %s was Available again", block))
	}
	return fails, voids
}

// written is the first allocation of claim in the watch of dir, as JSON:
// what the driver wrote, if a refusal may be its doing.
func written(dir, claim string) string {
	claims, _ := g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "watch-resourceclaims.json")) // allocated reports it
	for _, c := range claims {
		if string(c.UID) == claim && c.Status.Allocation != nil {
			b, _ := json.Marshal(c.Status.Allocation) // of API types
			return string(b)
		}
	}
	return "null"
}

// blocksOf returns each block that claim ever had in the watch of dir.
func blocksOf(dir, claim string) (blocks []string) {
	claims, _ := g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "watch-resourceclaims.json")) // allocated reports it
	for _, c := range claims {
		if string(c.UID) != claim || c.Status.Allocation == nil {
			continue
		}
		for _, r := range c.Status.Allocation.Devices.Results {
			if r.Driver == "dra.voip" && !slices.Contains(blocks, r.Device) {
				blocks = append(blocks, r.Device)
			}
		}
	}
	return blocks
}

// holds reads in the state.db at path whether block's holder is claim,
// and whether a grant intent names claim.
func holds(path, block, claim string) (held, granted bool, err error) {
	seen := false
	err = viewRecords(path, func(tx *state.LocalTx, r string) error {
		b, ok, err := tx.Block(r, block)
		if err != nil {
			return err
		}
		seen, held = seen || ok, held || ok && b.ClaimUID == claim
		intents, err := tx.Intents(r)
		for _, in := range intents {
			granted = granted || in.Kind == state.IntentGrant && in.Body.ClaimUID == claim
		}
		return err
	})
	if err == nil && !seen {
		err = fmt.Errorf("no block %s in %s", block, filepath.Base(path))
	}
	return held, granted, err
}

// allocated reads the watch of the claims in dir: whether it showed
// block allocated to claim holder, and to which other claims meanwhile.
// A deleted claim has none. What it returns before an error stands.
func allocated(dir, block, holder string) (held bool, others []string, err error) {
	claims, err := g1.WatchEvents[resourceapi.ResourceClaim](filepath.Join(dir, "watch-resourceclaims.json"))
	if err == nil {
		_, err = os.Stat(filepath.Join(dir, "watch-resourceclaims.whole"))
	}
	has := map[string]bool{}
	for _, e := range claims {
		c := e.Object
		has[string(c.UID)] = e.Type != "DELETED" && c.Status.Allocation != nil && slices.ContainsFunc(c.Status.Allocation.Devices.Results,
			func(r resourceapi.DeviceRequestAllocationResult) bool {
				return r.Driver == "dra.voip" && r.Device == block
			})
		if !has[holder] {
			continue
		}
		held = true
		for u, h := range has {
			if h && u != holder && !slices.Contains(others, u) {
				others = append(others, u)
			}
		}
	}
	slices.Sort(others)
	return held, others, err
}
