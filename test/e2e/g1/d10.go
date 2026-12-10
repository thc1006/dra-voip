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
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
)

// Denied is what D10's publish-denied variant measured while a policy
// denied every write of dra.voip's slices and after it went away: the
// denials the apiserver counted for it, the reasons of the Events on the
// worker's Node in each phase, whether dra-voip-node's log names the
// denial, and the readiness of dra-voip-node at each poll while its
// slice had lacked relay-1's taint for over 10 s (Stale), then at the end.
type Denied struct {
	Denials       int
	During, After []string
	Logged        bool
	Stale         []bool
	ReadyAfter    bool
}

// Visible judges d10-visible of publish-denied: Events for the failed
// publication and the slice out of sync, the denial in the log, and an
// Event once the slice is in sync again.
func Visible(d Denied) Observation {
	c := check{kind: "d10-visible"}
	if d.Denials == 0 {
		c.voidf("precondition", "the apiserver counted no denial of the policy")
		return c.done()
	}
	for _, r := range []string{"ResourceSlicePublishFailed", "ResourceSliceOutOfSync"} {
		if !slices.Contains(d.During, r) {
			c.fail("no %s Event on the Node while %d writes were denied", r, d.Denials)
		}
	}
	if !d.Logged {
		c.fail("dra-voip-node's log does not name the denial")
	}
	if !slices.Contains(d.After, "ResourceSliceInSync") {
		c.fail("no ResourceSliceInSync Event once the policy was gone")
	}
	return c.done()
}

// Readiness judges d10-readiness of publish-denied: dra-voip-node is not
// ready while its slice is out of sync, and ready again after.
func Readiness(d Denied) Observation {
	c := check{kind: "d10-readiness"}
	switch {
	case d.Denials == 0:
		c.voidf("precondition", "the apiserver counted no denial of the policy")
	case len(d.Stale) == 0:
		c.voidf("observation-requirement", "the slice never lacked relay-1's taint for over 10 s")
	case !slices.Contains(d.Stale, false):
		c.fail("dra-voip-node stayed ready at %d polls while its slice was out of sync", len(d.Stale))
	case !d.ReadyAfter:
		c.fail("dra-voip-node was not ready again once the policy was gone")
	}
	return c.done()
}

// SecondLayer judges d10-second-layer: once relay-1 freed block, the
// Prepares of claim, which the scheduler gave the block from its stale
// slice, fail until the record makes the block Available again. It is
// void when no Prepare of claim came before that.
func SecondLayer(record []events.Event, block, claim string) Observation {
	c := check{kind: "d10-second-layer"}
	var freed, available uint64
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block {
			switch {
			case d.To == "Cleaning" && freed == 0:
				freed = e.Seq
			case d.To == "Available" && freed > 0 && available == 0:
				available = e.Seq
			}
		}
	}
	if freed == 0 {
		c.voidf("observation-requirement", "%s never went to Cleaning in %d events", block, len(record))
		return c.done()
	}
	refused := 0
	for _, e := range record {
		var d struct{ Claim, CDIID string }
		if e.Kind != "prepare-result" || json.Unmarshal(e.Data, &d) != nil || d.Claim != claim || e.Seq < freed || (available > 0 && e.Seq > available) {
			continue
		}
		if d.CDIID != "" {
			c.fail("claim %s was prepared in event %d, while %s was not Available", claim, e.Seq, block)
		} else {
			refused++
		}
	}
	if refused == 0 && len(c.fails) == 0 {
		c.voidf("observation-requirement", "no Prepare of claim %s between events %d and %d, so the second layer was not reached", claim, freed, available)
	}
	return c.done()
}

// policyDenials sums, in the apiserver's metrics, the checks of the
// admission policy that ended in a denial.
func policyDenials(metrics []byte, policy string) int {
	n := 0
	for l := range strings.Lines(string(metrics)) {
		if strings.HasPrefix(l, "apiserver_validating_admission_policy_check_total{") &&
			strings.Contains(l, `policy="`+policy+`"`) && strings.Contains(l, `enforcement_action="deny"`) {
			f := strings.Fields(l)
			v, _ := strconv.ParseFloat(f[len(f)-1], 64)
			n += int(v)
		}
	}
	return n
}
