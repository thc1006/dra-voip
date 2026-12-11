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
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
)

// refusals are the reasons of items 3 and 4 of Prepare, internal/node's
// BlockHeld and BlockNotAvailable.
var refusals = []string{"BlockHeld: ", "BlockNotAvailable: "}

// refusal reports whether msg gives the reason of item 3 or 4.
func refusal(msg string) bool {
	return strings.Contains(msg, refusals[0]) || strings.Contains(msg, refusals[1])
}

// DelOrder judges k01-del-order on the event record of the node of block,
// whose relay was deleted while the waiter's claim waited for it. The
// round starts when block first leaves Available and ends with its
// commit from Cooling to Available; until that commit every Prepare of
// the waiter is refused by item 3 or 4.
func DelOrder(record []events.Event, block, waiter string) Observation {
	c := check{kind: "k01-del-order"}
	var left, free uint64
	for i, e := range record {
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d is missing from the record", i+1)
			return c.done()
		}
		if free != 0 || e.Kind != "block-state" && e.Kind != "prepare-result" {
			continue
		}
		var d struct{ Block, From, To, Claim, CDIID, Error string }
		if err := json.Unmarshal(e.Data, &d); err != nil {
			c.voidf("observation-requirement", "event %d: %v", e.Seq, err)
			continue
		}
		switch {
		case d.Block == block && left == 0 && d.From == "Available":
			left = e.Seq
		case d.Block == block && left != 0 && d.From == "Cooling" && d.To == "Available":
			free = e.Seq
		case d.Claim != waiter:
		case d.CDIID != "":
			c.fail("claim %s was prepared in event %d, before %s was Available again", waiter, e.Seq, block)
		case !refusal(d.Error):
			c.voidf("observation-requirement", "claim %s was refused in event %d by none of items 3 and 4: %q", waiter, e.Seq, d.Error)
		}
	}
	switch {
	case left == 0:
		c.voidf("observation-requirement", "%s never left Available", block)
	case free == 0:
		c.voidf("observation-requirement", "%s left Available in event %d and was not Available again", block, left)
	default:
		// The order of the commit and the first publication without a
		// taint needs events dra-voip-node does not write yet.
		c.voidf("observation-requirement", "the record shows neither the devices given to PublishResources nor the slices the node watched, so event %d cannot be ordered before %s is published without a taint", free, block)
	}
	return c.done()
}
