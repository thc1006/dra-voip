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
	"slices"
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

// heldStates are the states of a block that a claim holds.
var heldStates = []string{"Prepared", "Starting", "Serving", "Draining"}

// DelOrder judges k01-del-order on the event record of the node of block,
// whose relay was deleted while the waiter's claim waited for it. The
// round starts when block first leaves Available and ends with its
// commit from Cooling to Available; until that commit every Prepare of
// the waiter is refused by item 3 or 4, and no publication or slice the
// node saw shows block without a taint after one of its kind showed it
// with a taint. A record with a gap is judged up to it, and is void at best.
func DelOrder(record []events.Event, block, waiter string) Observation {
	c := check{kind: "k01-del-order"}
	record, _ = c.untilGap(record, func(e events.Event) bool {
		var d struct{ Block, From string }
		return e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && (d.From == "Available" || slices.Contains(heldStates, d.From))
	})
	var left, free int // places in record, from 1
	// Of each kind, whether an event after left showed block with a taint,
	// and the first event after that which showed it without one.
	tainted, untainted := map[string]bool{}, map[string]int{}
	for i, e := range record {
		if !slices.Contains([]string{"block-state", "prepare-result", "publish-resources", "slice-seen"}, e.Kind) {
			continue
		}
		var d struct {
			Block, From, To, Claim, CDIID, Error string
			Devices                              map[string]string
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			c.voidf("observation-requirement", "event %d: %v", e.Seq, err)
			continue
		}
		t, ok := d.Devices[block]
		switch {
		case e.Kind == "publish-resources" || e.Kind == "slice-seen":
			// One read before left, or the slice it replaces, is not new.
			switch {
			case left == 0 || !ok || untainted[e.Kind] != 0:
			case t != "":
				tainted[e.Kind] = true
			case tainted[e.Kind]:
				untainted[e.Kind] = i + 1
			}
		case free != 0:
		case d.Block == block && left == 0 && d.From == "Available":
			left = i + 1
		case d.Block == block && left == 0 && slices.Contains(heldStates, d.From):
			// The round has begun; the next leave may be the waiter's.
			c.voidf("observation-requirement", "%s was %s in event %d, and the record does not show it leave Available", block, d.From, e.Seq)
			left = i + 1
		case d.Block == block && left != 0 && d.From == "Cooling" && d.To == "Available":
			free = i + 1
		case d.Claim != waiter || left == 0:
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
	}
	for _, kind := range []string{"publish-resources", "slice-seen"} {
		switch seq := untainted[kind]; {
		case seq != 0 && (free == 0 || seq < free):
			c.fail("%s event %d shows %s without a taint before its commit to Available", kind, seq, block)
		case seq == 0 && free != 0:
			c.voidf("observation-requirement", "no %s event after event %d shows %s with a taint and then without one", kind, left, block)
		}
	}
	return c.done()
}
