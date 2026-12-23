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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// sec returns the time i seconds into the run.
func sec(i float64) time.Time { return testStart.Add(time.Duration(i * float64(time.Second))) }

func request(i float64, method, id string) sipPacket {
	return sipPacket{at: sec(i), m: sipmsg.Message{IsRequest: true, Method: method, CallID: id, CSeqMethod: method}}
}

func response(i float64, status int, id string) sipPacket {
	return sipPacket{at: sec(i), m: sipmsg.Message{Status: status, CallID: id, CSeqMethod: "INVITE"}}
}

func offer(i float64, id string) ngstream.Message {
	return ngstream.Message{At: sec(i), Value: map[string]any{"command": "offer", "call-id": id}}
}

// want checks that o is of kind and holds when reason is empty, or else
// has result with one reason, which contains reason.
func want(t *testing.T, name, kind string, o g1.Observation, result runjson.JudgmentResult, reason string) {
	t.Helper()
	switch {
	case o.Kind != kind:
		t.Errorf("%s: kind %q, want %q", name, o.Kind, kind)
	case reason == "" && o.Result != "holds":
		t.Errorf("%s: %s %v, want holds", name, o.Result, o.Reasons)
	case reason != "" && (o.Result != result || len(o.Reasons) != 1 || !strings.Contains(string(o.Reasons[0]), reason)):
		t.Errorf("%s: %s %v, want %s for %q only", name, o.Result, o.Reasons, result, reason)
	}
}

// scheduled returns the steps, calls and cutoff of a run whose schedule
// holds: c3 lands on R in its second try, 4 s after its trigger, c5's BYE
// comes 13 s before the cutoff at 40 s and c2 rings from 12 s.
func scheduled() ([]step, map[string]call, time.Time) {
	var steps []step
	for i := range scheduleSteps {
		steps = append(steps, step{sec(float64(5 * i)), sec(float64(5*i + 1))})
	}
	cs := map[string]call{
		"c2": {ids: []string{"m05c2-a"}, sip: []sipPacket{request(11, "INVITE", "m05c2-a"), response(12, 180, "m05c2-a"), response(45, 200, "m05c2-a")}},
		"c3": {ids: []string{"m05c3-a", "m05c3-b"}, sip: []sipPacket{request(21, "INVITE", "m05c3-a"), request(24, "INVITE", "m05c3-b")},
			ng: map[string][]ngstream.Message{"R2": {offer(21, "m05c3-a")}, "R": {offer(24, "m05c3-b")}}},
		"c5": {ids: []string{"m05c5-a"}, sip: []sipPacket{request(11, "INVITE", "m05c5-a"), request(27, "BYE", "m05c5-a")}},
	}
	return steps, cs, sec(40)
}

func TestM05Steps(t *testing.T) {
	var log []gatefault.HoldEvent
	for i := range scheduleSteps {
		log = append(log, gatefault.HoldEvent{At: sec(float64(2 * i)), What: fmt.Sprintf("trigger %d", i+1)},
			gatefault.HoldEvent{At: sec(float64(2*i + 1)), What: fmt.Sprintf("action %d placed m05c%d-a", i+1, i)})
	}
	got := steps(log)
	if len(got) != scheduleSteps || !got[6].trigger.Equal(sec(12)) || !got[6].action.Equal(sec(13)) {
		t.Errorf("steps of a whole log = %v, want %d steps, the last at 12 s and 13 s", got, scheduleSteps)
	}
	if got := steps(slices.Delete(slices.Clone(log), 5, 6)); len(got) != 2 {
		t.Errorf("steps without step 3's action = %v, want steps 1 and 2", got)
	}
	// "trigger 1" and "action 1" must not match step 10's lines.
	log[0].What, log[1].What = "trigger 10", "action 10"
	if got := steps(log); len(got) != 0 {
		t.Errorf("steps with step 10's lines for step 1's = %v, want none", got)
	}
}

func TestM05Schedule(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(steps []step, cs map[string]call) []step
		void   string
	}{
		{"as scheduled", nil, ""},
		{"c5's BYE 25 s before the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c5"].sip[1].at = sec(15)
			return steps
		}, ""},
		{"c5's BYE 26 s before the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c5"].sip[1].at = sec(14)
			return steps
		}, "c5's BYE"},
		{"no BYE of c5", func(steps []step, cs map[string]call) []step {
			cs["c5"] = call{sip: cs["c5"].sip[:1]}
			return steps
		}, "c5's BYE"},
		{"c2 answered before the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[2].at = sec(39)
			return steps
		}, "c2 was not ringing"},
		{"c2 only in progress", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[1].m.Status = 183
			return steps
		}, "c2 was not ringing"},
		{"a 200 to another request of c2", func(steps []step, cs map[string]call) []step {
			c := cs["c2"]
			c.sip = append(c.sip, sipPacket{at: sec(30), m: sipmsg.Message{Status: 200, CallID: "m05c2-a", CSeqMethod: "OPTIONS"}})
			cs["c2"] = c
			return steps
		}, ""},
		{"c2 rang after the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[1].at = sec(41)
			return steps
		}, "c2 was not ringing"},
		{"c3 on R2", func(steps []step, cs map[string]call) []step {
			c := cs["c3"]
			c.ids = c.ids[:1]
			cs["c3"] = c
			return steps
		}, "c3 did not land"},
		{"c3 in its first try", func(steps []step, cs map[string]call) []step {
			cs["c3"] = call{ids: []string{"m05c3-a"}, sip: []sipPacket{request(21, "INVITE", "m05c3-a")},
				ng: map[string][]ngstream.Message{"R": {offer(21, "m05c3-a")}}}
			return steps
		}, ""},
		{"c3 only deleted on R", func(steps []step, cs map[string]call) []step {
			cs["c3"].ng["R"][0].Value["command"] = "delete"
			return steps
		}, "c3 did not land"},
		{"c3 in a fourth try", func(steps []step, cs map[string]call) []step {
			c := cs["c3"]
			c.ids = append([]string{"m05c3-1", "m05c3-2"}, c.ids...)
			cs["c3"] = c
			return steps
		}, ""},
		{"c3 in a fifth try", func(steps []step, cs map[string]call) []step {
			c := cs["c3"]
			c.ids = append([]string{"m05c3-1", "m05c3-2", "m05c3-3"}, c.ids...)
			cs["c3"] = c
			return steps
		}, "c3 did not land"},
		{"c3 landed 10 s after its trigger", func(steps []step, cs map[string]call) []step {
			cs["c3"].sip[1].at = sec(30)
			return steps
		}, ""},
		{"c3 landed 11 s after its trigger", func(steps []step, cs map[string]call) []step {
			cs["c3"].sip[1].at = sec(31)
			return steps
		}, "more than 10s after"},
		{"a step that acted before its trigger", func(steps []step, cs map[string]call) []step {
			steps[3].action = sec(14)
			return steps
		}, "step 4 acted"},
		{"a trigger before the step before acted", func(steps []step, cs map[string]call) []step {
			steps[3].trigger = sec(10)
			return steps
		}, "step 4 acted"},
		{"a step missing", func(steps []step, cs map[string]call) []step { return steps[:6] }, "6 steps"},
		{"no step of c3's INVITE", func(steps []step, cs map[string]call) []step { return steps[:4] }, "4 steps"},
	} {
		steps, cs, td := scheduled()
		if tc.change != nil {
			steps = tc.change(steps, cs)
		}
		want(t, tc.name, "m05-schedule-precondition", schedule(steps, cs, td), "void", tc.void)
	}
}

func TestM05Stall(t *testing.T) {
	// Kamailio's lines as in a kind run of M10 whose hold lasted 6.4 s.
	const (
		timeoutR  = ` 1(14) ERROR: rtpengine [rtpengine.c:4485]: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
		deleteR   = ` 1(14) ERROR: rtpengine [rtpengine.c:4485]: send_rtpp_command(): timeout waiting reply for command "delete" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
		timeoutR2 = ` 1(14) ERROR: rtpengine [rtpengine.c:4485]: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.12:16439>` + "\n"
		other     = ` 1(14) ERROR: rtpengine [rtpengine.c:3872]: rtpp_function_call(): no available proxies` + "\n"
	)
	for _, tc := range []struct {
		name, log, void string
	}{
		{"no timeout", other, ""},
		{"Kamailio gave up on R", other + timeoutR, "gave up on R"},
		{"Kamailio gave up on R's delete", deleteR, "gave up on R"},
		{"Kamailio gave up on R2", timeoutR2, ""},
	} {
		want(t, tc.name, "m05-stall-precondition", stall([]byte(tc.log), testGates["R"]), "void", tc.void)
	}
}

func TestM05Cutoff(t *testing.T) {
	hold := []gatefault.HoldEvent{{At: sec(20), What: "hit gate/request-read"}, {At: sec(23), What: "released gate/request-read"}}
	for _, tc := range []struct {
		name string
		td   time.Time
		hold []gatefault.HoldEvent
		void string
	}{
		{"inside the hold", sec(21), hold, ""},
		{"at the hit", sec(20), hold, "not inside the hold"},
		{"at the release", sec(23), hold, "not inside the hold"},
		{"after the release", sec(24), hold, "not inside the hold"},
		{"no admission closed", time.Time{}, hold, "not inside the hold"},
		{"no release", sec(21), hold[:1], "not inside the hold"},
		{"no hit", sec(21), hold[1:], "not inside the hold"},
		{"another point's hold", sec(21), []gatefault.HoldEvent{{At: sec(20), What: "hit gate/offer-admitted"}, hold[1]}, "not inside the hold"},
	} {
		want(t, tc.name, "m05-cutoff-precondition", cutoff(tc.hold, tc.td), "void", tc.void)
	}
}

func TestM05Placement(t *testing.T) {
	cs := map[string]call{"c1": {ids: []string{"m05c1-a"}}, "c2": {ids: []string{"m05c2-a"}}, "c5": {ids: []string{"m05c5-a"}}}
	var records []journal.Record
	for i, id := range []string{"m05c1-a", "m05c2-a", "m05c5-a"} {
		rid := string(rune('1' + i))
		records = append(records, journal.Record{Kind: journal.Request, ID: rid, CallID: id}, journal.Record{Kind: journal.Reply, ID: rid, CallID: id, Result: "ok"})
	}
	want(t, "all offered", "m05-placement-precondition", placement(records, cs), "void", "")
	refused := slices.Clone(records)
	refused[3].Result = "error"
	want(t, "c2 refused", "m05-placement-precondition", placement(refused, cs), "void", "of c2")
	want(t, "c1 not offered", "m05-placement-precondition", placement(records[2:], cs), "void", "of c1")
	want(t, "c5 not offered", "m05-placement-precondition", placement(records[:4], cs), "void", "of c5")
}
