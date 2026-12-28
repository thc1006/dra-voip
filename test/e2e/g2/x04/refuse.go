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
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// RefuseLayers judges x04-refuse-layers: while A's claim held its block,
// the API never showed the block allocated to another claim, and no
// AuthorizeStart of the claim New of handover.json succeeded before the
// block was Available again. A watch of the claims that did not run to
// the end or never showed A's claim with the block, or a record that lost
// an event before then or never shows that, voids it. In stale-sender the
// record must go on past row 20 instead, and the watch must show New as
// relay C's. The variant refuse, which writes such an allocation, is
// not judged yet.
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
	if slices.Contains(steps, "refuse") {
		return g1.NewObservation(kind, nil, []string{"the refusals of the relay whose allocation was written are not judged yet"}), nil
	}
	var fails, voids []string
	if h.New == "" {
		voids = append(voids, "handover.json names no claim of the relay after A")
	}
	record, err := workerRecord(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	held, shared, err := allocated(dir, h.Block, h.Old)
	if err != nil {
		voids = append(voids, fmt.Sprintf("the watch of the claims is not whole: %v", g0a.MaskText(dir, err.Error())))
	}
	if !held {
		voids = append(voids, fmt.Sprintf("the watch never showed A's claim with %s", h.Block))
	}
	for _, c := range shared {
		fails = append(fails, fmt.Sprintf("claim %s was allocated %s while A's claim held it", c, h.Block))
	}

	_, _, until := afterCleaning(record, h.Block)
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
		if voids = append(voids, holes...); endedBefore(record, end) {
			voids = append(voids, fmt.Sprintf("the record has no event later than %s, when the wait of claim %s ended", end.Format(time.RFC3339Nano), h.New))
		}
	}
	for _, e := range record {
		var d struct{ Claim, Result string }
		if e.Kind == "authorize-result" && e.Boottime <= until && json.Unmarshal(e.Data, &d) == nil && d.Claim == h.New && d.Result == "OK" {
			fails = append(fails, fmt.Sprintf("claim %s was authorized in event %d of process %s, before %s was Available again", h.New, e.Seq, e.Process, h.Block))
		}
	}
	return g1.NewObservation(kind, fails, voids), nil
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
