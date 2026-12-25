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
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/ngstream"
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
	c2 := call{ids: []string{"m05c2-a"}, ng: map[string][]ngstream.Message{"R": {req(11, "1_1", "offer", "r1"), req(45, "2_1", "answer", "r2")}}}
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
		want(t, tc.name, "m05-c2-answer", answered(c2, sec(40), late(records, sent)), "fail", tc.fail)
	}
}

func TestM05N1(t *testing.T) {
	n1 := call{ids: []string{"m05n1-a"}, sip: []sipPacket{request(41, "INVITE", "m05n1-a")}}
	records := []journal.Record{{Kind: journal.Request, ID: "r1", CallID: "m05c1-a"}}
	dirs := []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"command": "list"}}}},
		{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"result": "ok", "calls": []any{"m05c1-a"}}}}}}
	want(t, "refused", "m05-n1", refusedN1(n1, sec(40), records, nil, dirs), "fail", "")
	want(t, "no INVITE of n1", "m05-n1", refusedN1(call{}, sec(40), records, nil, dirs), "void", "no INVITE of n1")
	journaled := append(slices.Clone(records), journal.Record{Kind: journal.Request, ID: "r2", CallID: "m05n1-a"})
	want(t, "no cutoff", "m05-n1", refusedN1(n1, time.Time{}, journaled, nil, dirs), "void", "no time of R's cutoff")
	for _, td := range []time.Time{sec(41), sec(42)} {
		want(t, "INVITE not after the cutoff", "m05-n1", refusedN1(n1, td, journaled, nil, dirs), "void", "n1 was not placed after")
	}
	late := n1
	late.ng = map[string][]ngstream.Message{"R": {{At: sec(43), Value: map[string]any{"command": "offer"}}}}
	want(t, "INVITE before the cutoff, offer after it", "m05-n1", refusedN1(late, sec(42), journaled, nil, dirs), "fail", "R's journal has a record of n1")
	want(t, "in R's journal", "m05-n1", refusedN1(n1, sec(40), journaled, nil, dirs), "fail", "R's journal has a record of n1")
	uninvited := call{ids: n1.ids}
	want(t, "Call-IDs but no INVITE", "m05-n1", refusedN1(uninvited, sec(40), records, nil, dirs), "void", "no INVITE of n1")
	if o := refusedN1(uninvited, sec(40), journaled, nil, dirs); o.Result != "fail" {
		t.Errorf("no INVITE, in R's journal: %s %v, want fail", o.Result, o.Reasons)
	}
	listed := slices.Clone(dirs)
	listed[1].Messages = []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"result": "ok", "calls": []any{"m05c1-a", "m05n1-a"}}}}
	offered := []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "g-2", Value: map[string]any{"command": "offer", "call-id": "m05n1-a"}}}}}
	want(t, "offered to R's RTPengine", "m05-n1", refusedN1(n1, sec(40), records, nil, offered), "fail", "carries n1 under cookie g-2")
	want(t, "listed by R's RTPengine", "m05-n1", refusedN1(n1, sec(40), records, nil, listed), "fail", "carries n1 under cookie g-1")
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
	want(t, "held, resumed and ended on R", "m05-c1-dialog", dialog(c1, sec(40), late(records, sent)), "fail", "")
	for i, reason := range map[int]string{4: "the offer under cookie 4_1", 5: "the answer under cookie 5_1", 6: "the delete under cookie 6_1"} {
		refused := slices.Clone(records)
		refused[2*i+1].Result = "error"
		want(t, reason+" refused", "m05-c1-dialog", dialog(c1, sec(40), late(refused, sent)), "fail", reason)
	}
	withR2 := c1
	withR2.ng = map[string][]ngstream.Message{"R": c1.ng["R"], "R2": c1.ng["R"][6:]}
	want(t, "a delete to R2 too", "m05-c1-dialog", dialog(withR2, sec(40), late(records, sent)), "fail", "Kamailio sent R2 c1's delete")
}
