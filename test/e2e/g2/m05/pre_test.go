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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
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
			cs["c5"] = call{ids: cs["c5"].ids, sip: cs["c5"].sip[:1]}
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
		{"c2 answered just within its bound", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[2].at = sec(110.9)
			return steps
		}, ""},
		{"c2 answered at its bound", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[2].at = sec(111)
			return steps
		}, "c2's INVITE got its final response 200 after 1m40s"},
		{"c2 refused past its bound", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[2] = response(131, 503, "m05c2-a")
			return steps
		}, ""},
		{"c2 ended by the INVITE timer", func(steps []step, cs map[string]call) []step {
			cs["c2"].sip[2] = response(131, 408, "m05c2-a")
			return steps
		}, "it got 408 after 2m0s"},
		{"c2 answered at its bound after a 200 to another request", func(steps []step, cs map[string]call) []step {
			c := cs["c2"]
			c.sip[2].at = sec(111)
			c.sip = slices.Insert(c.sip, 2, sipPacket{at: sec(30), m: sipmsg.Message{Status: 200, CallID: "m05c2-a", CSeqMethod: "OPTIONS"}})
			cs["c2"] = c
			return steps
		}, "final response 200"},
		{"a re-INVITE of c2 answered past the bound", func(steps []step, cs map[string]call) []step {
			c := cs["c2"]
			c.sip = append(c.sip, request(110, "INVITE", "m05c2-a"), response(112, 200, "m05c2-a"))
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
		{"c3 landed 12 s after its trigger, c5's BYE 25 s before the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c3"].sip[1].at, cs["c5"].sip[1].at = sec(32), sec(15)
			return steps
		}, ""},
		{"c3 landed 12 s after its trigger, c5's BYE 26 s before the cutoff", func(steps []step, cs map[string]call) []step {
			cs["c3"].sip[1].at, cs["c5"].sip[1].at = sec(32), sec(14)
			return steps
		}, "not within 25s before the cutoff"},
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
		missed2, late2 := timeC2(cs["c2"], td, false)
		missed3, late3 := timeC3(cs["c3"], false)
		missed5, late5 := timeC5(cs["c5"], td, false)
		got := slices.Concat(missed2, late2, missed3, late3, missed5, late5)
		for _, r := range schedule(steps).Reasons {
			got = append(got, string(r))
		}
		if tc.void == "" && len(got) > 0 || tc.void != "" && (len(got) != 1 || !strings.Contains(got[0], tc.void)) {
			t.Errorf("%s: void for %q, want %q only", tc.name, got, tc.void)
		}
	}
}

func TestM05Timed(t *testing.T) {
	holds := g1.NewObservation("m05-c2-answer", nil, nil)
	failed := g1.NewObservation("m05-c2-answer", []string{"R refused it"}, nil)
	why := []string{"too late"}
	for _, tc := range []struct {
		name         string
		o            g1.Observation
		missed, late []string
		result       runjson.JudgmentResult
		reason       string
	}{
		{"holds in time", holds, nil, nil, "holds", ""},
		{"failed in time", failed, nil, nil, "fail", "R refused it"},
		{"holds, late", holds, nil, why, "void", "too late"},
		{"failed, late", failed, nil, why, "fail", "R refused it"},
		{"holds, missed", holds, why, nil, "void", "too late"},
		{"failed, missed", failed, why, nil, "void", "too late"},
	} {
		want(t, tc.name, "m05-c2-answer", timed(tc.o, tc.missed, tc.late), tc.result, tc.reason)
	}
	// Without a BYE, RTPengine keeps c5 whatever R does.
	if missed, late := timeC5(call{}, sec(40), false); len(missed) != 1 || len(late) != 0 {
		t.Errorf("timeC5() without a BYE = %q, %q; want one missed", missed, late)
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
		want(t, tc.name, "m05-cutoff", cutoff(tc.hold, tc.td), "void", tc.void)
	}
}

// accept returns journal records in which R accepted the offer of each of ids.
func accept(ids ...string) []journal.Record {
	var records []journal.Record
	for i, id := range ids {
		rid := fmt.Sprintf("r%d", i+1)
		records = append(records, journal.Record{Kind: journal.Request, ID: rid, CallID: id}, journal.Record{Kind: journal.Reply, ID: rid, CallID: id, Result: "ok"})
	}
	return records
}

func TestM05Placement(t *testing.T) {
	cs := map[string]call{}
	for i, name := range []string{"c1", "c2", "c5"} {
		m := offer(1, "m05"+name+"-a")
		m.Cookie, m.Value["dra-request-id"] = fmt.Sprintf("%d_1", i+1), fmt.Sprintf("r%d", i+1)
		cs[name] = call{ids: []string{"m05" + name + "-a"}, ng: map[string][]ngstream.Message{"R": {m}}}
	}
	records := accept("m05c1-a", "m05c2-a", "m05c5-a")
	refused := slices.Clone(records)
	refused[3].Result = "error"
	unknown := slices.Clone(records)
	unknown[1] = journal.Record{Kind: journal.Unknown, ID: "r1", CallID: "m05c1-a"}
	gate := []capture.UDP{datagram(2, testGates["R"], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "2_1 "+dict("error-reason", "no ports", "result", "error"))}
	onR2 := maps.Clone(cs)
	onR2["c5"] = call{ids: []string{"m05c5-a"}, ng: map[string][]ngstream.Message{"R2": cs["c5"].ng["R"]}}
	unseen := maps.Clone(cs)
	unseen["c1"] = call{}
	for _, tc := range []struct {
		name    string
		cs      map[string]call
		records []journal.Record
		lost    error
		void    string
	}{
		{"all accepted", cs, records, nil, ""},
		{"c2 refused", cs, refused, nil, `R: it did not accept c2: offer of m05c2-a at 2026-12-21T10:00:01Z; its gate answered map[error-reason:no ports result:error]; its journal has the outcome "error"`},
		{"c1's outcome unknown", cs, unknown, nil, `did not accept c1: offer of m05c1-a at 2026-12-21T10:00:01Z; its journal has the outcome "unknown"`},
		{"c1 not in R's journal", cs, records[2:], nil, "R: it did not accept c1: offer of m05c1-a at"},
		{"c5 on R2", onR2, records[:4], nil, `environment: Kamailio sent R no offer of c5, Call-IDs ["m05c5-a"]`},
		{"c1 not captured", unseen, records[2:], nil, "environment: Kamailio sent R no offer of c1"},
		{"c1 not captured, the capture not whole", unseen, records, errors.New("lost"), ""},
		{"c5's offer to R not captured, the capture not whole", onR2, records[:4], errors.New("lost"), `no offer of c5 to R in a capture that is not whole, Call-IDs ["m05c5-a"]`},
	} {
		want(t, tc.name, "m05-placement", placement(tc.cs, gatefault.Late{Gate: gate, GateErr: tc.lost, Journal: tc.records}, testGates["R"]), "void", tc.void)
	}
}
