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

package gatefault

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// ng returns an NG datagram under cookie of the dictionary kv, key after value.
func ng(cookie string, kv ...string) []byte {
	b := cookie + " d"
	for _, s := range kv {
		b += strconv.Itoa(len(s)) + ":" + s
	}
	return []byte(b + "e")
}

// ms is n milliseconds after t0.
func ms(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }

// late returns an M10 run that passes: A offered at 50 ms, X at 100 ms,
// held from 200 ms, admission closed at 2 s, X released at 2.5 s and
// refused at 2.6 s; A deleted at 10 s, then the seal and the drain's end.
func late() Late {
	return Late{
		X:       "x1",
		A:       "a1",
		Hold:    []HoldEvent{{ms(200), "hit gate/request-read"}, {ms(2500), "released gate/request-read"}},
		Closed:  Closed{requested: ms(1900), At: ms(2000), sent: 9, waited: time.Millisecond},
		Drained: ms(12000),
		Gate: []capture.UDP{
			{At: ms(50), Payload: ng("k8", "command", "offer", "call-id", "a1")},
			{At: ms(100), Payload: ng("k9", "command", "offer", "call-id", "x1")},
			{At: ms(1100), Payload: ng("k9", "command", "offer", "call-id", "x1")},
			{At: ms(2600), Payload: ng("k9", "result", "error", "error-reason", refused)},
			{At: ms(10000), Payload: ng("k20", "command", "delete", "call-id", "a1", "dra-request-id", "r9")},
		},
		Backend: []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "e-10", Value: map[string]any{"command": "delete", "call-id": "a1"}}}},
			{Messages: []ngstream.Message{{Cookie: "e-11", Value: map[string]any{"result": "ok", "calls": []any{}}}}}},
		Journal: []journal.Record{{Seq: 5, Kind: journal.Request, ID: "r9", CallID: "a1"}, {Seq: 6, Kind: journal.Reply, ID: "r9", CallID: "a1", Result: "ok"},
			{Seq: 7, Kind: journal.Seal}},
		AHeard: nil,
	}
}

func m10(l Late) []g1.Observation {
	return []g1.Observation{M10Held(l), UntilDelete("m10-kept", l, l.A), Refused("m10-refused", l, l.A), Barrier("m10-barrier", l, l.A)}
}

// Barrier needs each call it is given deleted before the seal, and both
// rows take the kind they are given.
func TestBarrierCalls(t *testing.T) {
	l := late()
	l.Gate = append(l.Gate, capture.UDP{At: ms(60), Payload: ng("k7", "command", "offer", "call-id", "c9")})
	for _, calls := range [][]string{{"a1", "c9"}, {"c9", "a1"}} {
		o := Barrier("m05-barrier", l, calls...)
		if want := "acceptance-limit/m05-barrier: the journal is sealed before c9 ended"; o.Result != "fail" || !slices.Contains(o.Reasons, runjson.Reason(want)) {
			t.Errorf("Barrier of %q, c9 never deleted = %+v, want it failed with %q", calls, o, want)
		}
	}
	if o := Refused("m05-c3-refused", l); o.Kind != "m05-c3-refused" {
		t.Errorf("Refused's kind = %q, want m05-c3-refused", o.Kind)
	}
	// Without X no refusal is there for the drain to end after.
	l = late()
	l.X, l.Drained = "", time.Time{}
	if o := Barrier("m05-barrier", l, "a1"); o.Result != "holds" {
		t.Errorf("Barrier without X and the drain's end = %+v, want it to hold", o)
	}
}

// Only a record that RTPengine dropped the call by itself voids m10-kept.
func TestUntilDelete(t *testing.T) {
	rec := func(k journal.Kind, id string) journal.Record { return journal.Record{Kind: k, ID: id, CallID: "a1"} }
	ok := func(id string) journal.Record { r := rec(journal.Reply, id); r.Result = "ok"; return r }
	warned := func(id string) journal.Record { r := ok(id); r.Warning = true; return r }
	seal, gone, dropped := journal.Record{Kind: journal.Seal}, rec(journal.Gone, ""), rec(journal.Dropped, "")
	for _, tc := range []struct {
		name string
		j    []journal.Record
		want runjson.JudgmentResult
	}{
		{"deleted", []journal.Record{ok("r8"), rec(journal.Request, "r9"), ok("r9"), seal}, "holds"},
		{"dropped", []journal.Record{ok("r8"), dropped, seal}, "void"},
		{"delete warned, then gone", []journal.Record{ok("r8"), rec(journal.Request, "r9"), rec(journal.Unknown, "r9"), warned("r9"), gone, seal}, "void"},
		{"delete warned alone", []journal.Record{ok("r8"), rec(journal.Request, "r9"), warned("r9"), seal}, "holds"},
		{"delete timed out, then gone", []journal.Record{ok("r8"), rec(journal.Request, "r9"), rec(journal.Unknown, "r9"), gone, seal}, "holds"},
		{"offer warned, delete timed out, then gone", []journal.Record{ok("r7"), warned("r8"), rec(journal.Request, "r9"), gone, seal}, "holds"},
		{"never taken, delete warned, then gone", []journal.Record{rec(journal.Request, "r8"), warned("r9"), gone, seal}, "holds"},
		{"another call dropped", []journal.Record{ok("r8"), {Kind: journal.Dropped, CallID: "c9"}, seal}, "holds"},
		{"dropped after the seal", []journal.Record{ok("r8"), seal, dropped}, "holds"},
		{"no record", nil, "holds"},
	} {
		if o := UntilDelete("m10-kept", Late{Journal: tc.j}, "a1"); o.Result != tc.want {
			t.Errorf("%s: m10-kept %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
	o := UntilDelete("m10-kept", Late{Journal: []journal.Record{dropped, seal}, BackendErr: errors.New("backend.pcap: cut")}, "a1")
	if o.Result != "void" || len(o.Reasons) != 2 || !strings.Contains(string(o.Reasons[1]), "cannot confirm that RTPengine dropped a1: backend.pcap: cut") {
		t.Errorf("dropped, backend.pcap cut: m10-kept %s %q", o.Result, o.Reasons)
	}
}

// When RTPengine dropped A, the gate may seal its journal while it holds
// X: X's answer then says that, or never comes. X fails the row all the
// same at RTPengine, in the journal or with any other answer.
func TestRefusedAfterDrop(t *testing.T) {
	sealedFirst := func(l *Late) {
		l.Gate[3].Payload = ng("k9", "result", "error", "error-reason", sealed)
		l.Journal = []journal.Record{{Kind: journal.Dropped, CallID: "a1", Result: "error"}, {Kind: journal.Seal}}
	}
	for _, tc := range []struct {
		name string
		want runjson.JudgmentResult
		mod  func(l *Late)
	}{
		{"journal sealed", "void", func(*Late) {}},
		{"no answer", "void", func(l *Late) { l.Gate = slices.Delete(l.Gate, 3, 4) }},
		{"admission closed", "holds", func(l *Late) { l.Gate[3].Payload = ng("k9", "result", "error", "error-reason", refused) }},
		{"journal sealed, A not dropped", "fail", func(l *Late) { l.Journal = l.Journal[1:] }},
		{"journal sealed, A not dropped, a packet lost", "fail", func(l *Late) { l.Journal, l.GateErr = l.Journal[1:], errors.New("1 dropped") }},
		{"another answer", "fail", func(l *Late) { l.Gate[3].Payload = ng("k9", "result", "ok") }},
		{"journal sealed, the journal cut", "void", func(l *Late) { l.Journal, l.JournalCut = nil, errors.New("cut") }},
		{"no answer, the journal cut", "void", func(l *Late) {
			l.Gate, l.Journal, l.JournalCut = slices.Delete(l.Gate, 3, 4), nil, errors.New("cut")
		}},
		{"journal sealed, A not dropped, the journal cut after its seal", "fail", func(l *Late) { l.Journal, l.JournalCut = l.Journal[1:], errors.New("cut") }},
		{"another answer, the journal cut", "fail", func(l *Late) {
			l.Gate[3].Payload, l.Journal, l.JournalCut = ng("k9", "result", "ok"), nil, errors.New("cut")
		}},
		{"X at RTPengine", "fail", func(l *Late) {
			l.Backend[0].Messages = append(l.Backend[0].Messages, ngstream.Message{Cookie: "e-12", Value: map[string]any{"command": "offer", "call-id": "x1"}})
		}},
		{"X in the journal", "fail", func(l *Late) { l.Journal = append(l.Journal, journal.Record{Kind: journal.Request, CallID: "x1"}) }},
	} {
		l := late()
		sealedFirst(&l)
		tc.mod(&l)
		if o := Refused("m10-refused", l, "a1"); o.Result != tc.want {
			t.Errorf("%s: m10-refused %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestM10(t *testing.T) {
	forwarded := func(l *Late) {
		l.Backend[0].Messages = append(l.Backend[0].Messages, ngstream.Message{Cookie: "e-12", Value: map[string]any{"command": "offer", "call-id": "x1"}})
	}
	// queried is RTPengine's answer to a query for call: it has no such call.
	queried := func(l *Late, call string) {
		l.Backend[0].Messages = append(l.Backend[0].Messages, ngstream.Message{Cookie: "e-20", Value: map[string]any{"command": "query", "call-id": call}})
		l.Backend[1].Messages = append(l.Backend[1].Messages, ngstream.Message{Cookie: "e-20", Value: map[string]any{"result": "error", "error-reason": "Unknown call-id"}})
	}
	dropped := func(l *Late) {
		queried(l, "a1")
		l.Journal = []journal.Record{{Kind: journal.Dropped, CallID: "a1", Result: "error"}, {Kind: journal.Seal}}
	}
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(l *Late)
	}{
		{"refused late", "PASS", "", func(*Late) {}},
		{"cutoff after the release", "INVALID", "not in that order", func(l *Late) { l.Closed.At = t0.Add(3 * time.Second) }},
		{"offered after the cutoff", "INVALID", "no offer of x1 before", func(l *Late) { l.Gate[1].At, l.Gate[2].At = l.Gate[3].At, l.Gate[3].At }},
		{"A not heard", "INVALID", "call a1: ua-a does not hear ua-b", func(l *Late) { l.AHeard = errors.New("ua-a does not hear ua-b") }},
		{"A not carried by R", "INVALID", "R did not carry A", func(l *Late) { l.Gate, l.Journal = l.Gate[1:4], l.Journal[2:] }},
		{"A ended before the cutoff", "INVALID", "a1 ended before admission closed", func(l *Late) { l.Gate[4].At = ms(1500) }},
		{"another call ended before the cutoff", "PASS", "", func(l *Late) {
			l.Gate = slices.Insert(l.Gate, 3, capture.UDP{At: ms(1500), Payload: ng("k15", "command", "delete", "call-id", "b1")})
		}},
		{"A in the journal alone, never deleted", "FAIL", "sealed before a1", func(l *Late) {
			l.Gate, l.Journal = l.Gate[1:4], []journal.Record{{Kind: journal.Request, ID: "r8", CallID: "a1"}, {Kind: journal.Seal}}
		}},
		{"A at RTPengine alone, never deleted", "FAIL", "sealed before a1", func(l *Late) {
			l.Gate, l.Journal, l.Backend[0].Messages[0].Value["command"] = l.Gate[1:4], l.Journal[2:], "offer"
		}},
		{"A at RTPengine alone, gate.pcap unreadable", "FAIL", "sealed before a1", func(l *Late) {
			l.Gate, l.GateErr = nil, errors.New("gate.pcap: missing")
			l.Journal, l.Backend[0].Messages[0].Value["command"] = l.Journal[2:], "offer"
		}},
		{"X's refusal lost", "INVALID", "1 dropped", func(l *Late) {
			l.Gate, l.GateErr = slices.Delete(l.Gate, 3, 4), errors.New("1 dropped")
		}},
		{"X never sent to R", "INVALID", "gate.pcap has no offer of x1", func(l *Late) { l.Gate = slices.Delete(l.Gate, 1, 4) }},
		{"X never sent to R, but in the journal", "FAIL", "a record of x1", func(l *Late) {
			l.Gate = slices.Delete(l.Gate, 1, 4)
			l.Journal = append(l.Journal, journal.Record{Seq: 8, Kind: journal.Request, CallID: "x1"})
		}},
		{"A's delete by the gate", "PASS", "", func(l *Late) { l.Journal[0].ID, l.Journal[1].ID = "", "" }},
		{"another call's delete by the gate", "FAIL", "sealed before a1", func(l *Late) { l.Journal[1].ID, l.Journal[1].CallID = "", "c9" }},
		{"A's delete warned, then gone", "INVALID", "RTPengine dropped a1 before its delete", func(l *Late) {
			queried(l, "a1")
			l.Journal[1].Warning = true
			l.Journal = slices.Insert(l.Journal, 2, journal.Record{Kind: journal.Gone, CallID: "a1", Result: "error"})
			l.Journal = slices.Insert(l.Journal, 0, journal.Record{Kind: journal.Reply, ID: "r8", CallID: "a1", Result: "ok"})
		}},
		{"A's delete timed out, then gone", "PASS", "", func(l *Late) {
			queried(l, "a1")
			l.Journal[1] = journal.Record{Kind: journal.Unknown, ID: "r9", CallID: "a1"}
			l.Journal = slices.Insert(l.Journal, 2, journal.Record{Kind: journal.Gone, CallID: "a1", Result: "error"})
		}},
		{"A dropped by RTPengine", "INVALID", "RTPengine dropped a1 before its delete", dropped},
		{"A dropped, no query for it", "FAIL", "never answered that to a query", func(l *Late) {
			dropped(l)
			l.Backend[0].Messages = l.Backend[0].Messages[:1]
		}},
		{"A dropped, only another call queried", "FAIL", "never answered that to a query", func(l *Late) {
			dropped(l)
			l.Backend[0].Messages[1].Value["call-id"] = "c9"
		}},
		{"A dropped, but RTPengine still had it", "FAIL", "never answered that to a query", func(l *Late) {
			dropped(l)
			l.Backend[1].Messages[1].Value = map[string]any{"result": "ok"}
		}},
		{"A gone after a time-out, no query for it", "FAIL", "never answered that to a query", func(l *Late) {
			l.Journal[1] = journal.Record{Kind: journal.Unknown, ID: "r9", CallID: "a1"}
			l.Journal = slices.Insert(l.Journal, 2, journal.Record{Kind: journal.Gone, CallID: "a1", Result: "error"})
		}},
		{"A dropped, the query lost", "INVALID", "backend.pcap cannot confirm that RTPengine dropped a1: 1 dropped", func(l *Late) {
			dropped(l)
			l.Backend, l.BackendErr = nil, errors.New("1 dropped")
		}},
		{"A dropped, X forwarded", "FAIL", "carries x1 under cookie e-12", func(l *Late) { dropped(l); forwarded(l) }},
		{"A dropped, X journaled", "FAIL", "a record of x1", func(l *Late) {
			dropped(l)
			l.Journal = append(l.Journal, journal.Record{Kind: journal.Request, CallID: "x1"})
		}},
		{"another call gone and dropped", "FAIL", "sealed before a1", func(l *Late) {
			l.Journal = []journal.Record{{Kind: journal.Gone, CallID: "c9"}, {Kind: journal.Dropped, CallID: "c9"}, {Kind: journal.Seal}}
		}},
		{"A gone after the seal", "FAIL", "sealed before a1", func(l *Late) {
			l.Journal = []journal.Record{{Kind: journal.Seal}, {Kind: journal.Gone, CallID: "a1"}}
		}},
		{"A's delete by the gate, warned", "FAIL", "sealed before a1", func(l *Late) { l.Journal[1].ID, l.Journal[1].Warning = "", true }},
		{"gate.pcap unreadable", "INVALID", "captures: gate", func(l *Late) { l.Gate, l.GateErr = nil, errors.New("gate.pcap: cut") }},
		{"forwarded", "FAIL", "carries x1 under cookie e-12", forwarded},
		{"forwarded, a packet lost", "FAIL", "carries x1 under cookie e-12", func(l *Late) { forwarded(l); l.BackendErr = errors.New("1 dropped") }},
		{"in the list", "FAIL", "carries x1 under cookie e-11", func(l *Late) { l.Backend[1].Messages[0].Value["calls"] = []any{"x1"} }},
		{"journaled", "FAIL", "a record of x1", func(l *Late) {
			l.Journal = append(l.Journal, journal.Record{Seq: 8, Kind: journal.Request, CallID: "x1"})
		}},
		{"journal cut", "INVALID", "journal cut", func(l *Late) { l.Journal, l.JournalCut = l.Journal[:1], errJournalCut }},
		{"journaled, journal cut", "FAIL", "a record of x1", func(l *Late) {
			l.Journal, l.JournalCut = []journal.Record{{Seq: 1, Kind: journal.Request, CallID: "x1"}}, errJournalCut
		}},
		{"sealed first, journal cut", "FAIL", "sealed before a1", func(l *Late) {
			l.Journal, l.JournalCut = []journal.Record{l.Journal[0], l.Journal[2]}, errJournalCut
		}},
		{"not refused", "FAIL", "did not refuse x1", func(l *Late) { l.Gate = append(l.Gate[:3], l.Gate[4]) }},
		{"refused for another reason", "FAIL", "answered x1's offer", func(l *Late) {
			l.Gate[3].Payload = ng("k9", "result", "error", "error-reason", "NG request not sent within 500ms")
		}},
		{"sealed first", "FAIL", "sealed before a1", func(l *Late) { l.Journal[1].Kind, l.Journal[2].Kind = journal.Seal, journal.Reply }},
		{"sealed first, a packet lost", "FAIL", "sealed before a1", func(l *Late) {
			l.Journal[1], l.Journal[2], l.GateErr = l.Journal[2], l.Journal[1], errors.New("1 dropped")
		}},
		{"A's delete lost", "INVALID", "1 dropped", func(l *Late) { l.Journal[1].ID, l.GateErr = "r0", errors.New("1 dropped") }},
		{"A's delete failed", "FAIL", "sealed before a1", func(l *Late) { l.Journal[1].Result = "error" }},
		{"A's delete warned", "FAIL", "sealed before a1", func(l *Late) { l.Journal[1].Warning = true }},
		// As in kind runs, A's offer has a request ID and its reply comes
		// before the seal; only the delete's reply counts.
		{"sealed after the offer's reply, before the delete's", "FAIL", "sealed before a1", func(l *Late) {
			l.Gate[0].Payload = ng("k8", "command", "offer", "call-id", "a1", "dra-request-id", "r8")
			l.Journal = []journal.Record{{Seq: 3, Kind: journal.Request, ID: "r8", CallID: "a1"}, {Seq: 4, Kind: journal.Reply, ID: "r8", CallID: "a1", Result: "ok"},
				{Seq: 5, Kind: journal.Request, ID: "r9", CallID: "a1"}, {Seq: 6, Kind: journal.Seal}, {Seq: 7, Kind: journal.Reply, ID: "r9", CallID: "a1", Result: "ok"}}
		}},
		{"refused before the release", "FAIL", "after the release", func(l *Late) { l.Gate[3].At = t0.Add(2400 * time.Millisecond) }},
		{"hit at the cutoff", "INVALID", "not in that order", func(l *Late) { l.Hold[0].At = l.Closed.At }},
		{"hold without the hit", "INVALID", "not in that order", func(l *Late) { l.Hold = l.Hold[1:] }},
		{"drained first", "FAIL", "drained at", func(l *Late) { l.Drained = t0.Add(2550 * time.Millisecond) }},
		{"drained first, refused twice", "FAIL", "drained at", func(l *Late) {
			l.Drained = t0.Add(2550 * time.Millisecond)
			again := l.Gate[3]
			again.At = ms(2700)
			l.Gate = slices.Insert(l.Gate, 4, again)
		}},
		{"drained first, a packet lost", "INVALID", "1 dropped", func(l *Late) { l.Drained, l.GateErr = t0.Add(2550*time.Millisecond), errors.New("1 dropped") }},
		{"not held, forwarded before the cutoff", "INVALID", "not held until after", func(l *Late) {
			l.Hold = nil
			forwarded(l)
			l.Backend[0].Messages[1].Cookie = "e-9"
		}},
		{"not held, forwarded after the cutoff", "FAIL", "first offer of x1 went to RTPengine under cookie e-12, after 9", func(l *Late) { l.Hold = nil; forwarded(l) }},
		{"not held, forwarded after the cutoff, a packet missed before it", "INVALID", "not held until after", func(l *Late) {
			forwarded(l)
			l.Hold, l.BackendErr = nil, errors.New("1 missed")
		}},
		{"not held, forwarded after the cutoff, a packet missed later", "FAIL", "under cookie e-2, after 1", func(l *Late) {
			forwarded(l)
			l.Hold, l.Closed.sent, l.BackendErr = nil, 1, errors.New("1 missed")
			l.Backend[0].Messages[0].Cookie, l.Backend[0].Messages[1].Cookie = "e-1", "e-2"
		}},
		{"not held, forwarded after the cutoff, a packet missed between them", "FAIL", "under cookie e-12, after 1", func(l *Late) {
			forwarded(l)
			l.Hold, l.Closed.sent, l.BackendErr = nil, 1, errors.New("1 missed")
			l.Backend[0].Messages[0].Cookie = "e-1"
		}},
		{"not held, forwarded after the cutoff, the last command before it missed", "INVALID", "not held until after", func(l *Late) {
			forwarded(l)
			l.Hold, l.Closed.sent, l.BackendErr = nil, 2, errors.New("1 missed")
			l.Backend[0].Messages[0].Cookie = "e-1"
		}},
		{"released but never hit, forwarded before the cutoff", "INVALID", "not held until after", func(l *Late) {
			l.Hold = l.Hold[1:]
			forwarded(l)
			l.Backend[0].Messages[1].Cookie = "e-9"
		}},
		{"no release, forwarded after the cutoff", "FAIL", "under cookie e-12, after 9", func(l *Late) { l.Hold = l.Hold[:1]; forwarded(l) }},
		{"no cutoff, forwarded", "INVALID", "not held until after", func(l *Late) { l.Closed = Closed{}; forwarded(l) }},
		{"hit after the cutoff, forwarded", "FAIL", "carries x1 under cookie e-12", func(l *Late) { l.Hold[0].At = ms(2100); forwarded(l) }},
		{"not held, refused as the drain ended", "INVALID", "not held until after", func(l *Late) { l.Hold, l.Drained = nil, ms(2550) }},
		{"not held, sealed first", "FAIL", "sealed before a1", func(l *Late) {
			l.Hold, l.Journal[1].Kind, l.Journal[2].Kind = nil, journal.Seal, journal.Reply
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := late()
			tc.mod(&l)
			v, reasons := verdict(m10(l)...)
			if v != tc.verdict || tc.reason != "" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
			if (tc.name == "no hit" || tc.name == "drained first, refused twice") && len(reasons) != 1 {
				t.Errorf("reasons %q, want one", reasons)
			}
		})
	}
}

// record writes, as ua's recording of call A in dir, seconds of the tone
// of UA of, as a kind run's UA leaves it.
func record(t *testing.T, dir, ua, of string, seconds int) {
	t.Helper()
	u, err := topology.G0a().UA(of)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "call-a", ua, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, seconds*8000)); err != nil {
		t.Fatal(err)
	}
}

// rewrite replaces the first from in file name with to.
func rewrite(t *testing.T, name, from, to string) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(from)) {
		t.Fatalf("%s has no %q", name, from)
	}
	if err := os.WriteFile(name, bytes.Replace(b, []byte(from), []byte(to), 1), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A kind run of M10's sigterm variant that passed, in testdata/m10 with
// call A's recordings written by the test: every observation holds but
// gatefault-image, which the test binary voids. Without ua-b's recording,
// or with one of 30 s of A's 120 s, or without backend.pcap, m10-held
// voids; a drain logged before X's refusal fails m10-barrier. A packet
// that gate.pcap lost voids m10-held too, but does not hide an answer that
// it has.
func TestM10KindRun(t *testing.T) {
	t.Parallel()
	heard := func(dir string) { record(t, dir, "ua-a", "ua-b", 120); record(t, dir, "ua-b", "ua-a", 120) }
	for _, tc := range []struct {
		name                   string
		mod                    func(dir string)
		held, refused, barrier string
	}{
		{"heard", heard, "m10-held holds", "m10-refused holds", "m10-barrier holds"},
		{"no recording of ua-b", func(dir string) { record(t, dir, "ua-a", "ua-b", 120) }, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"no recording, for G0's oracle to hear", func(dir string) {
			if err := os.CopyFS(filepath.Join(dir, "call-a"), fstest.MapFS{"run.json": {}}); err != nil {
				t.Fatal(err)
			}
		}, "m10-held holds", "m10-refused holds", "m10-barrier holds"},
		{"short recording", func(dir string) { record(t, dir, "ua-a", "ua-b", 120); record(t, dir, "ua-b", "ua-a", 30) }, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"exact close after the release", func(dir string) {
			heard(dir)
			// The log's millisecond is in the hold; the record's own time,
			// 24 µs after the release, is not.
			rewrite(t, filepath.Join(dir, "relay-R.log"), " at=2026-12-25T13:54:21.232797Z\n", " at=2026-12-25T13:54:21.240067Z\n")
		}, "m10-held void", "m10-refused void", "m10-barrier holds"},
		{"no backend.pcap", func(dir string) {
			heard(dir)
			if err := os.Remove(filepath.Join(dir, "backend.pcap")); err != nil {
				t.Fatal(err)
			}
		}, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"drained before the refusal", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "relay-R.log"), "time=2026-12-25T13:55:35.406Z level=INFO msg=drained ", "time=2026-12-25T13:54:21.000Z level=INFO msg=drained ")
		}, "m10-held holds", "m10-refused holds", "m10-barrier fail"},
		{"A's delete unknown to the journal", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "gate.pcap"), "-18626-2-d13:", "-18626-2-x13:")
		}, "m10-held holds", "m10-refused holds", "m10-barrier fail"},
		{"a packet dropped", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "gate.pcap.stderr"), "0 packets dropped", "1 packets dropped")
		}, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"a loopback packet at the gate", func(dir string) {
			heard(dir)
			name := filepath.Join(dir, "gate.pcap")
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			binary.BigEndian.PutUint16(b[24+16+8:], 772) // ARPHRD_LOOPBACK in the first frame's SLL2 header
			if err := os.WriteFile(name, b, 0o600); err != nil {
				t.Fatal(err)
			}
			rewrite(t, name+".stderr", "17 packets received", "18 packets received")
		}, "m10-held holds", "m10-refused holds", "m10-barrier holds"},
		{"a packet to RTPengine never written", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "backend.pcap.stderr"), "498 packets received", "499 packets received")
		}, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"a packet to RTPengine dropped", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "backend.pcap.stderr"), "0 packets dropped", "1 packets dropped")
		}, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"a later fragment missing", func(dir string) {
			heard(dir)
			dropFragment(t, dir)
		}, "m10-held void", "m10-refused holds", "m10-barrier holds"},
		{"another answer and a packet dropped", func(dir string) {
			heard(dir)
			rewrite(t, filepath.Join(dir, "gate.pcap"), "the relay drains", "the relay drain?")
			rewrite(t, filepath.Join(dir, "gate.pcap.stderr"), "0 packets dropped", "1 packets dropped")
		}, "m10-held void", "m10-refused fail", "m10-barrier holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := kindRun(t, "m10")
			tc.mod(dir)
			obs, err := M10(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"gatefault-hits holds", tc.held, "m10-kept holds", tc.refused, tc.barrier, "gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
			if got := kinds(obs); !slices.Equal(got, want) {
				t.Errorf("observations %q, want %q", got, want)
			}
		})
	}
	dir := kindRun(t, "m10")
	heard(dir)
	if err := os.Remove(filepath.Join(dir, "relay-pod.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := M10(dir); err != nil || !slices.Contains(kinds(obs), "gatefault-pod void") || !slices.Contains(kinds(obs), "m10-refused holds") {
		t.Errorf("M10 without relay-pod.json: %q, %v; want gatefault-pod void and m10-refused holds", kinds(obs), err)
	}
}

// dropFragment takes the first later fragment out of dir's gate.pcap, and
// off its tcpdump's count.
func dropFragment(t *testing.T, dir string) {
	t.Helper()
	name := filepath.Join(dir, "gate.pcap")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for at := 24; at < len(b); {
		ip := at + 16 + 20 // after the record's and SLL2's header
		end := at + 16 + int(binary.LittleEndian.Uint32(b[at+8:]))
		if binary.BigEndian.Uint16(b[ip+6:])&0x1fff != 0 {
			if err := os.WriteFile(name, slices.Delete(b, at, end), 0o600); err != nil {
				t.Fatal(err)
			}
			rewrite(t, name+".stderr", "17 packets captured\n17", "16 packets captured\n16")
			return
		}
		at = end
	}
	t.Fatal("gate.pcap has no later fragment")
}

// With R's log cut before its drained line, or that line of another epoch
// than R's, m10-barrier cannot hold. Nor can it with r-epoch cut, though
// the drain ended before X's refusal. A journal sealed too early fails it.
func TestM10NoDrained(t *testing.T) {
	t.Parallel()
	const drained, early = "time=2026-12-25T13:55:35.406Z level=INFO msg=drained epoch=", "time=2026-12-25T13:54:21Z level=INFO msg=drained epoch="
	const r = "2b6bc197e7b27b383c9df26735c805e2"
	cut := func(dir, file string, size int) {
		if err := os.Truncate(filepath.Join(dir, file), int64(size)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		mod  func(dir, log string)
		held string // m10-held's and m10-refused's result
		err  string
	}{
		{"log cut before the drained line", func(dir, log string) { cut(dir, "relay-R.log", strings.Index(log, drained)) }, "holds", ""},
		{"drained line of another epoch", func(dir, _ string) {
			rewrite(t, filepath.Join(dir, "relay-R.log"), drained+r, early+"0b2c0b2c0b2c0b2c0b2c0b2c0b2c0b2c")
		}, "holds", ""},
		{"r-epoch cut by 1 byte", func(dir, _ string) { cut(dir, "r-epoch", len(r)) }, "void", "r-epoch is cut"},
		{"r-epoch cut by 2 bytes, drained early", func(dir, _ string) {
			rewrite(t, filepath.Join(dir, "relay-R.log"), drained+r, early+r)
			cut(dir, "r-epoch", len(r)-1)
		}, "void", "r-epoch is cut"},
		{"r-epoch empty", func(dir, _ string) { cut(dir, "r-epoch", 0) }, "void", "r-epoch is cut"},
	} {
		dir := kindRun(t, "m10")
		record(t, dir, "ua-a", "ua-b", 120)
		record(t, dir, "ua-b", "ua-a", 120)
		log, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
		if err != nil {
			t.Fatal(err)
		}
		tc.mod(dir, string(log))
		want := []string{"gatefault-hits holds", "m10-held " + tc.held, "m10-kept holds", "m10-refused " + tc.held, "m10-barrier void", "gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
		obs, err := M10(dir)
		if got := kinds(obs); !slices.Equal(got, want) || !strings.Contains(fmt.Sprint(err), tc.err) || (err == nil) != (tc.err == "") {
			t.Errorf("%s: %q, %v; want %q and error %q", tc.name, got, err, want, tc.err)
		}
		rewrite(t, filepath.Join(dir, "gate.pcap"), "-18626-2-d13:", "-18626-2-x13:")
		if obs, _ := M10(dir); !slices.Contains(kinds(obs), "m10-barrier fail") {
			t.Errorf("%s, the journal sealed early: %q, want m10-barrier fail", tc.name, kinds(obs))
		}
	}
}
