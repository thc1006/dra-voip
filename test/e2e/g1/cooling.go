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
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Cooled is what the Cooling check saw of a block whose relay was
// deleted: its media counter before and after the injection, when it
// was made (zero in quiet), the quarantine reason it is to cause, the
// event record of its node and the BlockQuarantines at the end. The
// injection is a packet for CoolingInbound, and for CounterReset a reset of
// the counter below its base or, if Remade, a new table with the same count.
type Cooled struct {
	Block         string
	Before, After uint64
	Remade        bool
	// Seen is how many packets to the injection's address and port a
	// counter of the run's own saw on the node, 0 without one.
	Seen        uint64
	Sent        time.Time
	Reason      string
	Record      []events.Event
	Quarantines []v1alpha1.BlockQuarantine
}

// CoolingInbound judges cooling-inbound. An injection that took effect
// on the counter or its table, made while the record shows the block
// Cooling, moves it to Quarantined with a BlockQuarantine of c's reason;
// without one the block goes on to Available, never quarantined. A counter
// that did not move while c.Seen shows packets on the node fails.
func CoolingInbound(c Cooled) Observation {
	o := check{kind: "cooling-inbound"}
	var cooling, left int64
	var to string
	for _, e := range c.Record {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != c.Block {
			continue
		}
		switch {
		case cooling == 0 && d.To == "Cooling":
			cooling = e.Realtime
		case cooling != 0 && to == "" && d.From == "Cooling":
			left, to = e.Realtime, d.To
		}
	}
	var reasons []string
	for _, q := range c.Quarantines {
		if q.Spec.Block == c.Block {
			reasons = append(reasons, q.Spec.Reason)
		}
	}
	sent := c.Sent.UnixNano()
	switch {
	case cooling == 0:
		o.voidf("precondition", "the record never shows %s Cooling", c.Block)
	case c.Sent.IsZero():
		if to != "Available" || len(reasons) > 0 {
			o.fail("%s left Cooling for %q, quarantined for %q, want Available", c.Block, to, reasons)
		}
	case sent < cooling || left != 0 && left < sent:
		o.voidf("precondition", "the injection was made at %d, outside %s's Cooling from %d to %d", sent, c.Block, cooling, left)
	case c.Reason == "CoolingInbound" && c.After == c.Before && c.Seen > 0:
		o.fail("%d packets for %s reached the node, and its counter stayed at %d", c.Seen, c.Block, c.After)
	case c.Reason == "CoolingInbound" && c.After <= c.Before, c.Reason == "CounterReset" && (c.After > c.Before || (c.After == c.Before) != c.Remade):
		o.voidf("precondition", "the counter of %s went from %d to %d, which %s does not", c.Block, c.Before, c.After, c.Reason)
	default:
		if to != "Quarantined" || !slices.Contains(reasons, c.Reason) {
			o.fail("%s left Cooling for %q, quarantined for %q, want Quarantined for %s", c.Block, to, reasons, c.Reason)
		}
	}
	return o.done()
}

// CoolingAvailable judges cooling-available: the metrics of node's
// dra-voip-node in s count the n blocks Available that the node publishes
// as untainted devices in list, its slices. Without the metrics it is
// judged as metrics-served is, and without the slices it is void.
func CoolingAvailable(node string, s Scrapes, list []byte, n int) Observation {
	o := check{kind: "cooling-available"}
	if scrape := s.Texts["dra-voip-node-"+node]; len(scrape) == 0 {
		s.served(&o, "dra-voip-node", node)
	} else if !json.Valid(list) {
		o.voidf("observation-requirement", "the slices of %s were not read", node)
	} else if err := AvailableBlocks(scrape, n); err != nil {
		o.fail("%s: %v", node, err)
	}
	return o.done()
}

// AvailableBlocks says why scrape, the metrics of a node's dra-voip-node,
// does not count n blocks Available.
func AvailableBlocks(scrape []byte, n int) error {
	const series = `dra_voip_node_blocks{state="Available"}`
	for line := range strings.Lines(string(scrape)) {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			got, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil && got != float64(n) {
				err = fmt.Errorf("%s is %g, want %d", series, got, n)
			}
			return err
		}
	}
	return fmt.Errorf("no %s in the metrics", series)
}
