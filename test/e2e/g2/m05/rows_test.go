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
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// late returns what the rows read of a run whose captures are whole.
func late(records []journal.Record, sent []ngstream.Message) gatefault.Late {
	return gatefault.Late{Journal: records, Backend: []ngstream.Direction{{Messages: sent}}}
}

// answeredC2 returns c2 with an offer before the cutoff at 40 s and its
// answer after it, R's journal records with both accepted, and the
// messages R's gate sent RTPengine.
func answeredC2() (call, []journal.Record, []ngstream.Message) {
	req := func(i float64, cookie, command, id string) ngstream.Message {
		return ngstream.Message{At: sec(i), Cookie: cookie, Value: map[string]any{"command": command, "call-id": "m05c2-a", "dra-request-id": id}}
	}
	c2 := call{ids: []string{"m05c2-a"}, sip: []sipPacket{response(45, 200, "m05c2-a")}, ng: map[string][]ngstream.Message{"R": {req(11, "1_1", "offer", "r1"), req(45, "2_1", "answer", "r2")}}}
	var records []journal.Record
	var sent []ngstream.Message
	for _, r := range c2.ng["R"] {
		id := r.Value["dra-request-id"].(string)
		records = append(records, journal.Record{Kind: journal.Request, ID: id, CallID: "m05c2-a"}, journal.Record{Kind: journal.Reply, ID: id, CallID: "m05c2-a", Result: "ok"})
		sent = append(sent, ngstream.Message{At: r.At, Cookie: "g-" + id, Value: map[string]any{"command": r.Value["command"], "call-id": "m05c2-a"}})
	}
	return c2, records, sent
}

func TestM05C2Answer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(c2 *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message)
		fail   string
	}{
		{"answered", nil, ""},
		{"the answer refused", func(_ *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			records[3].Result = "error"
			return records, sent
		}, "no accepted reply to the answer"},
		{"the answer with a warning", func(_ *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			records[3].Warning = true
			return records, sent
		}, "no accepted reply to the answer"},
		{"the answer not forwarded", func(_ *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			return records, sent[:1]
		}, "reached R's RTPengine 0 times"},
		{"the answer forwarded twice", func(_ *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			return records, append(sent, sent[1])
		}, "reached R's RTPengine 2 times"},
		{"an offer of c2 after the cutoff with no reply", func(c2 *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			c2.ng["R"] = append(c2.ng["R"], ngstream.Message{At: sec(46), Cookie: "3_1", Value: map[string]any{"command": "offer", "call-id": "m05c2-a", "dra-request-id": "r3"}})
			return records, sent
		}, ""},
		{"the answer before the cutoff", func(c2 *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			c2.ng["R"][1].At = sec(39)
			return records, sent
		}, "no answer"},
		{"the answer to R2", func(c2 *call, records []journal.Record, sent []ngstream.Message) ([]journal.Record, []ngstream.Message) {
			c2.ng["R2"], c2.ng["R"] = c2.ng["R"][1:], c2.ng["R"][:1]
			return records, sent
		}, "no answer"},
	} {
		c2, records, sent := answeredC2()
		if tc.change != nil {
			records, sent = tc.change(&c2, records, sent)
		}
		want(t, tc.name, "m05-c2-answer", answered(c2, sec(40), giveUp{}, late(records, sent)), "fail", tc.fail)
	}
}

// Beside missed bytes, a message sent again over TCP may be in the
// capture's messages twice, under one cookie.
func TestM05C2AnswerSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name, cookie string
		err          error
		result       runjson.JudgmentResult
	}{
		{"whole capture", "g-r2", nil, "fail"},
		{"a packet missed", "g-r2", errors.New("1 missed"), "holds"},
		{"a packet missed, another cookie", "g-r9", errors.New("1 missed"), "fail"},
	} {
		c2, records, sent := answeredC2()
		again := sent[1]
		again.Cookie = tc.cookie
		l := late(records, append(sent, again))
		l.BackendErr = tc.err
		if o := answered(c2, sec(40), giveUp{}, l); o.Result != tc.result {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.result)
		}
	}
}

// c2's answer did not reach R, and Kamailio gave up on R at 50 s, after it
// had waited for R from 45 s on.
func TestM05C2AnswerGaveUp(t *testing.T) {
	gave := giveUp{true, sec(45), sec(50)}
	for _, tc := range []struct {
		name   string
		asked  float64 // when c2's UA answered, if it did
		toR2   float64 // when Kamailio sent R2 the answer, if it did
		offer  float64 // and when an offer of c2
		gave   giveUp
		result runjson.JudgmentResult
	}{
		{"answered before the wait", 44, 0, 0, gave, "fail"},
		{"answered during the wait", 45, 0, 0, gave, "void"},
		{"never answered", 0, 0, 0, gave, "void"},
		{"answered, R given up at an unknown time", 44, 0, 0, giveUp{yes: true}, "void"},
		{"answered, R not given up", 45, 0, 0, giveUp{}, "fail"},
		{"never answered, R not given up", 0, 0, 0, giveUp{}, "void"},
		{"sent R2 before R was given up", 46, 47, 0, gave, "fail"},
		{"sent R2 as R was given up", 46, 50, 0, gave, "void"},
		{"sent R2 before the cutoff", 46, 39, 0, gave, "void"},
		{"only an offer sent R2 before R was given up", 46, 0, 47, gave, "void"},
	} {
		c2, records, sent := answeredC2()
		c2.ng["R"], c2.sip = c2.ng["R"][:1], nil
		if tc.asked > 0 {
			c2.sip = append(c2.sip, response(tc.asked, 200, "m05c2-a"))
		}
		for command, at := range map[string]float64{"answer": tc.toR2, "offer": tc.offer} {
			if at > 0 {
				c2.ng["R2"] = append(c2.ng["R2"], ngstream.Message{At: sec(at), Cookie: "2_2", Value: map[string]any{"command": command, "call-id": "m05c2-a"}})
			}
		}
		want(t, tc.name, "m05-c2-answer", answered(c2, sec(40), tc.gave, late(records, sent)), tc.result, "no answer")
	}
}

func TestM05N1(t *testing.T) {
	n1 := call{ids: []string{"m05n1-a"}, sip: []sipPacket{request(41, "INVITE", "m05n1-a")},
		ng: map[string][]ngstream.Message{"R2": {offer(41, "m05n1-a")}}}
	bridge := []capture.UDP{sipDatagram(41, "INVITE", "m05n1-a", 0), sipDatagram(43, "INVITE", "m05n1-a", 503)}
	records := []journal.Record{{Kind: journal.Request, ID: "r1", CallID: "m05c1-a"}}
	dirs := []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"command": "list"}}}},
		{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"result": "ok", "calls": []any{"m05c1-a"}}}}}}
	want(t, "refused", "m05-n1", refusedN1(n1, sec(40), records, nil, dirs, bridge, nil, nil), "fail", "")
	want(t, "no INVITE of n1", "m05-n1", refusedN1(call{}, sec(40), records, nil, dirs, bridge, nil, nil), "void", "no INVITE of n1")
	journaled := append(slices.Clone(records), journal.Record{Kind: journal.Request, ID: "r2", CallID: "m05n1-a"})
	want(t, "no cutoff", "m05-n1", refusedN1(n1, time.Time{}, journaled, nil, dirs, bridge, nil, nil), "void", "no time of R's cutoff")
	for _, td := range []time.Time{sec(41), sec(42)} {
		want(t, "INVITE not after the cutoff", "m05-n1", refusedN1(n1, td, journaled, nil, dirs, bridge, nil, nil), "void", "n1 was not placed after")
	}
	late := n1
	late.ng = map[string][]ngstream.Message{"R2": n1.ng["R2"], "R": {{At: sec(43), Value: map[string]any{"command": "offer"}}}}
	want(t, "INVITE before the cutoff, offer after it", "m05-n1", refusedN1(late, sec(42), journaled, nil, dirs, bridge, nil, nil), "fail", "R's journal has a record of n1")
	want(t, "in R's journal", "m05-n1", refusedN1(n1, sec(40), journaled, nil, dirs, bridge, nil, nil), "fail", "R's journal has a record of n1")
	uninvited := call{ids: n1.ids}
	want(t, "Call-IDs but no INVITE", "m05-n1", refusedN1(uninvited, sec(40), records, nil, dirs, bridge, nil, nil), "void", "no INVITE of n1")
	if o := refusedN1(uninvited, sec(40), journaled, nil, dirs, bridge, nil, nil); o.Result != "fail" {
		t.Errorf("no INVITE, in R's journal: %s %v, want fail", o.Result, o.Reasons)
	}
	listed := slices.Clone(dirs)
	listed[1].Messages = []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"result": "ok", "calls": []any{"m05c1-a", "m05n1-a"}}}}
	offered := []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "g-2", Value: map[string]any{"command": "offer", "call-id": "m05n1-a"}}}}}
	want(t, "offered to R's RTPengine", "m05-n1", refusedN1(n1, sec(40), records, nil, offered, bridge, nil, nil), "fail", "carries n1 under cookie g-2")
	want(t, "listed by R's RTPengine", "m05-n1", refusedN1(n1, sec(40), records, nil, listed, bridge, nil, nil), "fail", "carries n1 under cookie g-1")

	unoffered, cut := n1, errors.New("cut")
	unoffered.ng = map[string][]ngstream.Message{"R2": {{At: sec(41), Value: map[string]any{"command": "delete", "call-id": "m05n1-a"}}}}
	want(t, "no offer to R2", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, nil, nil), "fail", "sent R2 no offer of n1")
	want(t, "no offer to R2, bridge not whole", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, cut, nil), "void", "not whole: cut")
	want(t, "an offer to R2, bridge not whole", "m05-n1", refusedN1(n1, sec(40), records, nil, dirs, bridge, cut, nil), "holds", "")
	want(t, "no offer to R2 within 1 s, the capture's end", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge[:1], nil, nil), "void", "ends before n1")
	waited := func(command, id string) map[string][]unanswered {
		return map[string][]unanswered{"R": {{first: sec(41), last: sec(45), value: map[string]any{"command": command, "call-id": id}}}}
	}
	for last, result := range map[float64]runjson.JudgmentResult{-21: "fail", -19: "void", 41: "void", 42: "fail"} {
		r2 := map[string][]unanswered{"R2": {{first: sec(last), last: sec(last)}}}
		want(t, fmt.Sprintf("R2 given up on for a request at %v s", last), "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, nil, r2), result, "R2")
	}
	want(t, "R left n1's offer unanswered", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, nil, waited("offer", "m05n1-a")), "void", "gave up on R")
	want(t, "R left c3's offer unanswered", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, nil, waited("offer", "m05c3-a")), "fail", "sent R2 no offer of n1")
	want(t, "R left n1's delete unanswered", "m05-n1", refusedN1(unoffered, sec(40), records, nil, dirs, bridge, nil, waited("delete", "m05n1-a")), "fail", "sent R2 no offer of n1")
	if o := refusedN1(unoffered, sec(40), journaled, nil, dirs, bridge, cut, waited("offer", "m05n1-a")); o.Result != "fail" {
		t.Errorf("no offer to R2, bridge not whole, in R's journal: %s %v, want fail", o.Result, o.Reasons)
	}
}

func TestM05C1Dialog(t *testing.T) {
	// c1's offer and answer before the cutoff at 40 s, then its hold,
	// its resume and its delete.
	commands := []string{"offer", "answer", "offer", "answer", "offer", "answer", "delete"}
	at := []float64{1, 2, 45, 45.1, 50, 50.1, 80}
	c1 := call{ids: []string{"m05c1-a"}}
	var records []journal.Record
	var sent []ngstream.Message
	c1.ng = map[string][]ngstream.Message{}
	for i, command := range commands {
		id := fmt.Sprintf("r%d", i)
		v := map[string]any{"command": command, "call-id": "m05c1-a", "to-tag": fmt.Sprint(i)}
		c1.ng["R"] = append(c1.ng["R"], ngstream.Message{At: sec(at[i]), Cookie: fmt.Sprintf("%d_1", i), Value: maps.Clone(v)})
		c1.ng["R"][i].Value["dra-request-id"] = id
		records = append(records, journal.Record{Kind: journal.Request, ID: id, CallID: "m05c1-a"}, journal.Record{Kind: journal.Reply, ID: id, CallID: "m05c1-a", Result: "ok"})
		sent = append(sent, ngstream.Message{At: sec(at[i]), Cookie: "g-" + id, Value: v})
	}
	want(t, "held, resumed and ended on R", "m05-c1-dialog", dialog(c1, sec(40), giveUp{}, late(records, sent)), "fail", "")
	for i, reason := range map[int]string{4: "the offer under cookie 4_1", 5: "the answer under cookie 5_1", 6: "the delete under cookie 6_1"} {
		refused := slices.Clone(records)
		refused[2*i+1].Result = "error"
		want(t, reason+" refused", "m05-c1-dialog", dialog(c1, sec(40), giveUp{}, late(refused, sent)), "fail", reason)
	}
	withR2 := c1
	withR2.ng = map[string][]ngstream.Message{"R": c1.ng["R"], "R2": c1.ng["R"][6:]}
	want(t, "a delete to R2 too", "m05-c1-dialog", dialog(withR2, sec(40), giveUp{}, late(records, sent)), "fail", "Kamailio sent R2 c1's delete")
	for _, tc := range []struct {
		name   string
		gave   giveUp
		result runjson.JudgmentResult
	}{
		{"as Kamailio gave up on R", giveUp{true, sec(75), sec(80)}, "void"},
		{"before it gave up", giveUp{true, sec(76), sec(81)}, "fail"},
		{"gave up at an unknown time", giveUp{yes: true}, "void"},
	} {
		want(t, "a delete to R2 too, "+tc.name, "m05-c1-dialog", dialog(withR2, sec(40), tc.gave, late(records, sent)), tc.result, "Kamailio sent R2 c1's delete")
	}
}

func TestM05Journal(t *testing.T) {
	kamailio := netip.AddrPortFrom(testTopology.Kamailio.IP, 40000)
	asked := func(command string) capture.UDP {
		return datagram(1, kamailio, testGates["R"], "1_1 "+dict("call-id", "m05c1-a", "command", command, "dra-request-id", "r1"))
	}
	ok := datagram(2, testGates["R"], kamailio, "1_1 "+dict("result", "ok"))
	refused := datagram(2, testGates["R"], kamailio, "1_1 "+dict("error-reason", "no ports", "result", "error"))
	reply := func(id, result string) []journal.Record {
		return []journal.Record{{Kind: journal.Reply, ID: id, CallID: "m05c1-a", Result: result}}
	}
	const none = "R's gate accepted the offer of m05c1-a under cookie 1_1, but its journal has no such reply"
	for _, tc := range []struct {
		name    string
		gate    []capture.UDP
		journal []journal.Record
		fail    string
	}{
		{"journaled", []capture.UDP{asked("offer"), ok}, reply("r1", "ok"), ""},
		{"no record", []capture.UDP{asked("offer"), ok}, nil, none},
		{"the reply sent twice", []capture.UDP{asked("offer"), asked("offer"), ok, ok}, nil, none},
		{"only the request", []capture.UDP{asked("offer"), ok}, []journal.Record{{Kind: journal.Request, ID: "r1"}}, none},
		{"an unknown outcome", []capture.UDP{asked("offer"), ok}, []journal.Record{{Kind: journal.Unknown, ID: "r1", Result: "ok"}}, none},
		{"a refusal", []capture.UDP{asked("offer"), ok}, reply("r1", "error"), none},
		{"another request's reply", []capture.UDP{asked("offer"), ok}, reply("r2", "ok"), none},
		{"an answer", []capture.UDP{asked("answer"), ok}, nil, "accepted the answer of m05c1-a"},
		{"a delete", []capture.UDP{asked("delete"), ok}, nil, ""},
		{"refused by the gate", []capture.UDP{asked("offer"), refused}, nil, ""},
		{"not answered", []capture.UDP{asked("offer")}, nil, ""},
		{"the request not captured", []capture.UDP{ok}, nil, ""},
	} {
		want(t, tc.name, "m05-journal", journaled(gatefault.Late{Gate: tc.gate, Journal: tc.journal}, testGates["R"]), "fail", tc.fail)
	}
	l := gatefault.Late{Gate: []capture.UDP{asked("offer"), ok}, JournalCut: errors.New("cut")}
	want(t, "no record, the journal cut", "m05-journal", journaled(l, testGates["R"]), "void", "cut")
	l.Journal = []journal.Record{{Kind: journal.Seal}}
	if o := journaled(l, testGates["R"]); o.Result != "fail" {
		t.Errorf("no record, the journal cut after its seal: %s %v, want fail", o.Result, o.Reasons)
	}
}

// Admission closes at 40 s and c3 is released at 41 s.
func TestM05C4(t *testing.T) {
	kamailio := netip.AddrPortFrom(testTopology.Kamailio.IP, 40000)
	c4 := call{ids: []string{"m05c4-a"}, ng: map[string][]ngstream.Message{"R": {{At: sec(29), Cookie: "4_1", Value: map[string]any{"command": "offer", "call-id": "m05c4-a"}}}}}
	gate := func(answer ...string) []capture.UDP {
		return []capture.UDP{datagram(30, testGates["R"], kamailio, "4_1 "+dict(answer...))}
	}
	late := gate("error-reason", "no NG reply within 500ms, outcome unknown", "result", "error")
	records := append(unknownOffer("r10", "m05c4-a"), journal.Record{Kind: journal.TombstoneClear, CallID: "m05c4-a"}, journal.Record{Kind: journal.Seal})
	taken := []journal.Record{records[0], records[2], records[5]} // as if the reply had come in time
	deleted := func(at float64) []ngstream.Direction {
		return []ngstream.Direction{{Messages: []ngstream.Message{{At: sec(at), Value: map[string]any{"command": "delete", "call-id": "m05c4-a"}}}}}
	}
	for _, tc := range []struct {
		name           string
		held           bool
		gate           []capture.UDP
		backend        []ngstream.Direction
		journal        []journal.Record
		cut            error
		result, reason string
	}{
		{"settled after the cutoff", true, late, deleted(42), records, nil, "holds", ""},
		{"settled before the cutoff", true, late, deleted(39), records, nil, "void", "sent m05c4-a's delete at 10:00:39"},
		{"answered ok", true, gate("result", "ok"), deleted(42), records, nil, "fail", "ok after its deadline"},
		{"answered ok, the journal cut", true, gate("result", "ok"), deleted(42), records[:4], errors.New("cut"), "fail", "ok after its deadline"},
		{"taken as in time", true, late, deleted(42), taken, nil, "fail", "does not say that the outcome"},
		{"taken as in time, and c2's outcome unknown", true, late, deleted(42), append(slices.Clone(taken), journal.Record{Kind: journal.Unknown, CallID: "m05c2-a"}), nil, "fail", "does not say that the outcome"},
		{"taken as in time, its delete's outcome unknown", true, late, deleted(42), append(slices.Clone(taken[:2]), journal.Record{Kind: journal.Request, ID: "r11", CallID: "m05c4-a"},
			journal.Record{Kind: journal.Unknown, ID: "r11", CallID: "m05c4-a"}, journal.Record{Kind: journal.Seal}), nil, "fail", "does not say that the outcome"},
		{"taken as in time, no seal", true, late, deleted(42), taken[:2], nil, "void", "no tombstone of m05c4-a"},
		{"not held", false, gate("result", "ok"), deleted(42), taken, nil, "void", "no tombstone of m05c4-a"},
		{"sealed before it was settled", true, late, deleted(42), slices.Delete(slices.Clone(records), 4, 5), nil, "fail", "sealed with m05c4-a's tombstone open"},
		{"the journal cut", true, late, deleted(42), records[:5], errors.New("cut"), "void", "cut"},
		{"not on R", true, nil, nil, nil, nil, "void", "R passed no offer of c4"},
	} {
		l := gatefault.Late{Closed: gatefault.Closed{At: sec(40)}, Gate: tc.gate, Backend: tc.backend, Journal: tc.journal, JournalCut: tc.cut,
			Hold: []gatefault.HoldEvent{{At: sec(30), What: "hit gate/request-read"}, {At: sec(41), What: "released gate/request-read"}}}
		if o := unsettled(c4, l, testGates["R"], tc.held); string(o.Result) != tc.result || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, o.Result, o.Reasons, tc.result, tc.reason)
		}
	}
}
