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
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
)

// Denied is what D10's publish-denied variant measured while a policy
// denied every write of dra.voip's slices and after it went away: the
// denials the apiserver counted for it, the reasons of the Events on the
// worker's Node in each phase, whether dra-voip-node's log names the
// denial, and the readiness of dra-voip-node at each poll while its
// slice had kept relay-1's taint for over 10 s after relay-1 went
// (Stale), then at the end.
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
		c.voidf("observation-requirement", "the slice never kept relay-1's taint for over 10 s after relay-1 went")
	case !slices.Contains(d.Stale, false):
		c.fail("dra-voip-node stayed ready at %d polls while its slice was out of sync", len(d.Stale))
	case !d.ReadyAfter:
		c.fail("dra-voip-node was not ready again once the policy was gone")
	}
	return c.done()
}

// notReached ends the reason of a second layer that no Prepare tried.
const notReached = "so the second layer was not reached"

// SecondLayer judges d10-second-layer: once relay-1 freed block, the
// Prepares of claim, which the scheduler gave the block from its stale
// slice, fail until the record makes the block Available again. It is void
// when no Prepare of claim came before that, or when the record ends first
// and shows no violation. A record with a gap is judged up to it, and is
// void at best.
func SecondLayer(record []events.Event, block, claim string) Observation {
	c := check{kind: "d10-second-layer"}
	if claim == "" {
		c.voidf("observation-requirement", "the claim that waited for a block was not read")
		return c.done()
	}
	record, _ = c.untilGap(record, func(e events.Event) bool {
		var d struct{ Block, To string }
		return e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.To == "Cleaning"
	})
	var freed, available int // places in record, from 1
	for i, e := range record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block {
			switch {
			case d.To == "Cleaning" && freed == 0:
				freed = i + 1
			case d.To == "Available" && freed > 0 && available == 0:
				available = i + 1
			}
		}
	}
	if freed == 0 {
		c.voidf("observation-requirement", "%s never went to Cleaning in %d events", block, len(record))
		return c.done()
	}
	refused := 0
	for i, e := range record {
		var d struct{ Claim, CDIID string }
		if e.Kind != "prepare-result" || json.Unmarshal(e.Data, &d) != nil || d.Claim != claim || i+1 < freed || (available > 0 && i+1 > available) {
			continue
		}
		if d.CDIID != "" {
			c.fail("claim %s was prepared in event %d, while %s was not Available", claim, e.Seq, block)
		} else {
			refused++
		}
	}
	switch {
	case len(c.fails) > 0:
	case available == 0:
		c.voidf("observation-requirement", "the record does not show %s Available again before it ends or has a gap", block)
	case refused == 0:
		c.voidf("observation-requirement", "no Prepare of claim %s between events %d and %d, "+notReached, claim, freed, available)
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

// Overlap is what D10's overlap-entry variant measured after entry B,
// whose ports overlap block A of the worker's record, went into the
// record: whether the API took it, each version of the worker's slices a
// watch saw from before the entry until the end (Whole when it ran
// throughout), and the messages of BlockNotPublished Events on the Node.
// Setup says why A was not published with its taint before the entry, if
// it was not.
type Overlap struct {
	A, B     string
	Setup    string
	Accepted bool
	Slices   []resourceapi.ResourceSlice
	Whole    bool
	Messages []string
}

// NotPublished judges d10-not-published and d10-visible of
// overlap-entry: B is never published, A stays published with its
// taint, and an Event names B as not published.
func NotPublished(o Overlap) []Observation {
	held, seen := check{kind: "d10-not-published"}, check{kind: "d10-visible"}
	switch {
	case o.Setup != "":
		held.voidf("precondition", "%s", o.Setup)
		seen.voidf("precondition", "%s", o.Setup)
		return []Observation{held.done(), seen.done()}
	case !o.Accepted:
		held.voidf("precondition", "the record did not take entry %s", o.B)
		seen.voidf("precondition", "the record did not take entry %s", o.B)
		return []Observation{held.done(), seen.done()}
	case !o.Whole || len(o.Slices) == 0:
		held.voidf("observation-requirement", "a slice watch with %d versions, whole %t", len(o.Slices), o.Whole)
	}
	for _, s := range o.Slices {
		i := slices.IndexFunc(s.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == o.A })
		switch {
		case slices.ContainsFunc(s.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == o.B }):
			held.fail("%s is published in slice %s at resourceVersion %s", o.B, s.Name, s.ResourceVersion)
		case i < 0:
			held.fail("%s is not in slice %s at resourceVersion %s", o.A, s.Name, s.ResourceVersion)
		case len(s.Spec.Devices[i].Taints) == 0:
			held.fail("%s has no taint in slice %s at resourceVersion %s", o.A, s.Name, s.ResourceVersion)
		}
	}
	if !slices.ContainsFunc(o.Messages, func(m string) bool { return strings.Contains(m, o.B) }) {
		seen.fail("no BlockNotPublished Event on the Node names %s (%d such Events)", o.B, len(o.Messages))
	}
	return []Observation{held.done(), seen.done()}
}

// Poll is the worker's slices at a poll Since kubelet restarted: their
// UIDs, each device's NoSchedule dra.voip/state taint ("" without one),
// and whether dra-voip-node there was Ready.
type Poll struct {
	Since   time.Duration
	UIDs    []string
	Devices map[string]string
	Ready   bool
}

// Restart is what D10's kubelet-restart variant measured: kubelet's PID
// before and after its restart, relay-1's block, the worker's slices
// before it and at each poll after it, and the reasons of the Events on
// the Node then.
type Restart struct {
	Block   string
	PIDs    [2]string
	Before  Poll
	Polls   []Poll
	Reasons []string
}

// Republish judges d10-republish: once kubelet deleted the worker's
// slices, dra-voip-node publishes the same devices and taints within
// 10 s; later, it must have sent ResourceSliceOutOfSync and, at a poll
// past notReady, failed readiness. It is void unless the slices before
// publish relay-1's block as Starting.
func Republish(r Restart) Observation {
	c := check{kind: "d10-republish"}
	gone := slices.IndexFunc(r.Polls, func(p Poll) bool {
		return !slices.ContainsFunc(p.UIDs, func(u string) bool { return slices.Contains(r.Before.UIDs, u) })
	})
	switch {
	case r.PIDs[0] == "" || r.PIDs[0] == r.PIDs[1]:
		c.voidf("precondition", "kubelet's PID went from %q to %q", r.PIDs[0], r.PIDs[1])
		return c.done()
	case r.Before.Devices[r.Block] != "Starting":
		c.voidf("precondition", "relay-1's block %s was not published as Starting before the restart", r.Block)
		return c.done()
	case len(r.Before.UIDs) == 0 || gone < 0:
		c.voidf("precondition", "the polls never saw the slices %v deleted", r.Before.UIDs)
		return c.done()
	}
	back := slices.IndexFunc(r.Polls[gone:], func(p Poll) bool { return len(p.UIDs) > 0 })
	if back < 0 {
		c.fail("no slice of the worker %s after its deletion", r.Polls[len(r.Polls)-1].Since-r.Polls[gone].Since)
		return c.done()
	}
	p := r.Polls[gone+back]
	if !maps.Equal(p.Devices, r.Before.Devices) {
		c.fail("the slices came back with %v, not %v", p.Devices, r.Before.Devices)
	}
	gap := p.Since - r.Polls[gone].Since
	if gap > 10*time.Second && !slices.Contains(r.Reasons, "ResourceSliceOutOfSync") {
		c.fail("the slices came back %s after their deletion, without a ResourceSliceOutOfSync Event", gap)
	}
	var past, shown bool
	for _, q := range r.Polls[gone : gone+back] {
		if q.Since-r.Polls[gone].Since > notReady {
			past, shown = true, shown || !q.Ready
		}
	}
	if past && !shown {
		c.fail("dra-voip-node stayed ready while its slices were gone for %s", gap)
	}
	return c.done()
}

// notReady is decision 11's 10 s, the chart's three failed probes 5 s apart, and 1 s for the status.
const notReady = 10*time.Second + 3*5*time.Second + time.Second
