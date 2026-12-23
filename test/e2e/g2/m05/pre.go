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

package m05

import (
	"bytes"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// The bounds of the schedule: c3 is placed at most c3Tries times and
// lands on R within c3Bound of its first INVITE's trigger, and c5's BYE
// comes at most byeBound before the cutoff, inside RTPengine's 30 s
// delete delay.
const (
	c3Tries  = 4
	c3Bound  = 10 * time.Second
	byeBound = 25 * time.Second
)

// step is one step of the schedule, as the driver's trigger log has it:
// when the driver saw its trigger and when it acted.
type step struct {
	trigger, action time.Time
}

// scheduleSteps is the schedule's length; c3's INVITE is step 5's action.
const scheduleSteps = 7

// steps returns the steps of the driver's trigger log, which has the
// format of hold.log: "trigger N" when the driver saw step N's trigger
// and "action N" when it acted, each maybe followed by a note. The list
// ends before the first step without both lines.
func steps(log []gatefault.HoldEvent) []step {
	var s []step
	for i := range scheduleSteps {
		trigger, ok1 := gatefault.At(log, fmt.Sprintf("trigger %d", i+1))
		action, ok2 := gatefault.At(log, fmt.Sprintf("action %d", i+1))
		if !ok1 || !ok2 {
			break
		}
		s = append(s, step{trigger, action})
	}
	return s
}

// schedule judges m05-schedule-precondition: each step acted after its
// trigger, which came after the step before acted; c3 landed on R within
// its bounds; c5's BYE came at most byeBound before td, the cutoff; and
// c2 was ringing at td, with a 180 and no final response.
func schedule(steps []step, cs map[string]call, td time.Time) g1.Observation {
	var voids []string
	if len(steps) != scheduleSteps {
		voids = append(voids, fmt.Sprintf("the trigger log has %d steps, want %d", len(steps), scheduleSteps))
	}
	for i, s := range steps {
		if s.action.Before(s.trigger) || i > 0 && s.trigger.Before(steps[i-1].action) {
			voids = append(voids, fmt.Sprintf("step %d acted at %s on a trigger at %s, out of order", i+1, s.action.Format(time.RFC3339Nano), s.trigger.Format(time.RFC3339Nano)))
		}
	}
	c3 := cs["c3"]
	landed := len(c3.ids) > 0 && slices.ContainsFunc(c3.ng["R"], func(m ngstream.Message) bool {
		return m.Value["command"] == "offer" && m.Value["call-id"] == c3.ids[len(c3.ids)-1]
	})
	switch {
	case !landed || len(c3.ids) > c3Tries:
		voids = append(voids, fmt.Sprintf("c3 did not land on R in %d tries: Call-IDs %q", c3Tries, c3.ids))
	case len(steps) >= 5 && sent(c3, "INVITE", c3.ids[len(c3.ids)-1]).After(steps[4].trigger.Add(c3Bound)):
		voids = append(voids, fmt.Sprintf("c3 landed on R more than %v after its trigger", c3Bound))
	}
	if bye := sent(cs["c5"], "BYE", ""); bye.Before(td.Add(-byeBound)) {
		voids = append(voids, fmt.Sprintf("c5's BYE at %s is not within %v before the cutoff at %s", bye.Format(time.RFC3339Nano), byeBound, td.Format(time.RFC3339Nano)))
	}
	var ringing, final bool
	for _, p := range cs["c2"].sip {
		if !p.m.IsRequest && p.m.CSeqMethod == "INVITE" && p.at.Before(td) {
			ringing, final = ringing || p.m.Status == 180, final || p.m.Status >= 200
		}
	}
	if !ringing || final {
		voids = append(voids, fmt.Sprintf("c2 was not ringing at the cutoff: 180 seen %t, final response %t", ringing, final))
	}
	return g1.NewObservation("m05-schedule-precondition", nil, voids)
}

// sent returns when c's first request of method was captured, of Call-ID
// id when id is set, or the zero time.
func sent(c call, method, id string) time.Time {
	for _, p := range c.sip {
		if p.m.Method == method && (id == "" || p.m.CallID == id) {
			return p.at
		}
	}
	return time.Time{}
}

// timeoutLine is what Kamailio logs as it disables a relay for 60 s (g2.cfg).
var timeoutLine = regexp.MustCompile(`send_rtpp_command\(\): timeout waiting reply for command "[^"]*" from RTPEngine <udp:([^>]+)>`)

// stall judges m05-stall-precondition: Kamailio's log has no timeout of
// R's gate at gate, which the hold of c3 can cause.
func stall(kamailioLog []byte, gate netip.AddrPort) g1.Observation {
	var voids []string
	for line := range bytes.Lines(kamailioLog) {
		if m := timeoutLine.FindSubmatch(line); m != nil && string(m[1]) == gate.String() {
			voids = append(voids, "Kamailio gave up on R: "+string(bytes.TrimSpace(line)))
		}
	}
	return g1.NewObservation("m05-stall-precondition", nil, voids)
}

// cutoff judges m05-cutoff-precondition: R's admission closed at td,
// after the hold helper's hit of c3's offer and before its release.
func cutoff(hold []gatefault.HoldEvent, td time.Time) g1.Observation {
	var voids []string
	hit, ok1 := gatefault.At(hold, "hit "+fault.GateRequestRead)
	released, ok2 := gatefault.At(hold, "released "+fault.GateRequestRead)
	if !ok1 || !ok2 || !hit.Before(td) || !td.Before(released) {
		voids = append(voids, fmt.Sprintf("admission closed at %s, not inside the hold of c3's offer from %s to %s",
			td.Format(time.RFC3339Nano), hit.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano)))
	}
	return g1.NewObservation("m05-cutoff-precondition", nil, voids)
}

// placement judges m05-placement-precondition: R's journal has the
// initial offer of c1, c2 and c5 with RTPengine's ok reply.
func placement(records []journal.Record, cs map[string]call) g1.Observation {
	var voids []string
	for _, name := range []string{"c1", "c2", "c5"} {
		if !slices.ContainsFunc(cs[name].ids, func(id string) bool { return g2.OfferedUnsealed(records, id) == nil }) {
			voids = append(voids, fmt.Sprintf("R's journal has no accepted offer of %s, Call-IDs %q", name, cs[name].ids))
		}
	}
	return g1.NewObservation("m05-placement-precondition", nil, voids)
}
