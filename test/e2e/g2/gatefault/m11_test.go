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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// raced returns an M11 run that passes: the drain held from 0, X's offer
// held from 100 ms; the drain released at 150 ms, drain requested at 155
// ms, the offer released 50 ms later and answered at 240 ms; admission
// closed at 260 ms after waiting 105 ms; X deleted, then the seal.
func raced() Raced {
	return Raced{
		X: "x1",
		Hold: []HoldEvent{{ms(0), "hit drain/before-close"}, {ms(100), "hit gate/offer-admitted"}, {ms(150), "released drain/before-close"},
			{ms(155), "drain requested"}, {ms(210), "wait 50ms"}, {ms(212), "released gate/offer-admitted"}},
		Closed: Closed{requested: ms(155), At: ms(260), sent: 7, waited: 105 * time.Millisecond},
		Gate: []capture.UDP{{At: ms(90), Payload: ng("k3", "command", "offer", "call-id", "x1")}, {At: ms(250), Payload: ng("k3", "result", "ok")},
			{At: ms(5000), Payload: ng("k4", "command", "delete", "call-id", "x1", "dra-request-id", "r5")}},
		Backend: []ngstream.Direction{
			{Messages: []ngstream.Message{{Cookie: "e-3", Value: map[string]any{"command": "offer", "call-id": "c0"}},
				{At: ms(213), Cookie: "e-7", Value: map[string]any{"command": "offer", "call-id": "x1"}},
				{Cookie: "e-8", Value: map[string]any{"command": "answer", "call-id": "c0"}}}},
			{Messages: []ngstream.Message{{At: ms(240), Cookie: "e-7", Value: map[string]any{"result": "ok"}}}},
		},
		Journal: []journal.Record{{Seq: 9, Kind: journal.Reply, ID: "r5", CallID: "x1", Result: "ok"}, {Seq: 10, Kind: journal.Seal}},
		Argv:    []string{"rtpengine", "--listen-ng=127.0.0.1:2223"},
		Node:    "worker-a",
		Block:   "b1",
	}
}

func m11(r Raced) []g1.Observation {
	return []g1.Observation{M11Held(r), M11OnePoint(r)}
}

func TestM11(t *testing.T) {
	newOffer := func(call, cookie string) func(r *Raced) {
		return func(r *Raced) {
			r.Backend[0].Messages = append(r.Backend[0].Messages, ngstream.Message{Cookie: cookie, Value: map[string]any{"command": "offer", "call-id": call}})
		}
	}
	// numbered numbers the gate's three commands from 1, X's offer as 2,
	// with a packet missed after them.
	numbered := func(r *Raced) {
		for i := range r.Backend[0].Messages {
			r.Backend[0].Messages[i].Cookie = fmt.Sprintf("e-%d", i+1)
		}
		r.Backend[1].Messages[0].Cookie, r.Closed.sent, r.BackendErr = "e-2", 2, errors.New("1 missed")
	}
	// gone gives the journal, in place of X's delete, a record of kind.
	gone := func(r *Raced, kind journal.Kind) {
		r.Journal = []journal.Record{{Kind: kind, CallID: "x1", Result: "error"}, {Kind: journal.Seal}}
	}
	queried := func(r *Raced, call string) {
		r.Backend[0].Messages = append(r.Backend[0].Messages, ngstream.Message{Cookie: "e-20", Value: map[string]any{"command": "query", "call-id": call}})
		r.Backend[1].Messages = append(r.Backend[1].Messages, ngstream.Message{Cookie: "e-20", Value: map[string]any{"result": "error", "error-reason": "Unknown call-id"}})
	}
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(r *Raced)
	}{
		{"forwarded before the close", "PASS", "", func(*Raced) {}},
		{"waited 50ms", "PASS", "", func(r *Raced) { r.Closed.waited = 50 * time.Millisecond }},
		{"waited 39ms", "INVALID", "under 40ms", func(r *Raced) { r.Closed.waited = 39 * time.Millisecond }},
		{"drain requested early", "INVALID", "not between", func(r *Raced) { r.Closed.requested = ms(140) }},
		{"drain requested late", "INVALID", "not between", func(r *Raced) { r.Closed.requested = ms(230) }},
		{"no hit of the offer", "INVALID", "not between", func(r *Raced) { r.Hold = slices.Delete(r.Hold, 1, 2) }},
		{"another offer held", "INVALID", "before the hold: the fault hit another", func(r *Raced) { r.Backend[0].Messages[1].At = ms(99) }},
		{"another offer held, closed before the reply", "FAIL", "before RTPengine's reply", func(r *Raced) {
			r.Backend[0].Messages[1].At, r.Closed.At = ms(99), ms(230)
		}},
		{"held long", "INVALID", "over 400ms", func(r *Raced) { r.Hold[5].At = ms(600) }},
		{"outcome unknown", "INVALID", "outcome unknown", func(r *Raced) {
			r.Gate[1].Payload = ng("k3", "result", "error", "error-reason", "no NG reply within 500ms, outcome unknown")
		}},
		{"terminated", "INVALID", "termination record", func(r *Raced) { r.Journal = append(r.Journal, journal.Record{Seq: 11, Kind: journal.Terminated}) }},
		{"quarantined", "INVALID", "b1 was quarantined", func(r *Raced) {
			r.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: "worker-a", Block: "b1"}}}
		}},
		{"new call after the close", "FAIL", "first offer of c9 went to RTPengine under cookie e-9", newOffer("c9", "e-9")},
		{"first offer lost", "INVALID", "1 missed", func(r *Raced) { newOffer("c9", "e-9")(r); r.BackendErr = errors.New("1 missed") }},
		{"new call after the close, a packet missed later", "FAIL", "first offer of c9 went to RTPengine under cookie e-4", func(r *Raced) { numbered(r); newOffer("c9", "e-4")(r) }},
		{"new call after the close, a packet missed between them", "FAIL", "first offer of c9 went to RTPengine under cookie e-5, after 3", func(r *Raced) { numbered(r); r.Closed.sent = 3; newOffer("c9", "e-5")(r) }},
		{"new call after the close, the last command before it missed", "INVALID", "1 missed", func(r *Raced) { numbered(r); r.Closed.sent = 4; newOffer("c9", "e-5")(r) }},
		{"the capture's first packet missed", "INVALID", "1 missed", func(r *Raced) {
			numbered(r)
			r.Backend[0].Messages = r.Backend[0].Messages[1:]
			newOffer("c0", "e-4")(r)
		}},
		{"X after the close", "FAIL", "first offer of x1", func(r *Raced) { r.Closed.sent = 6 }},
		{"closed before the reply", "FAIL", "before RTPengine's reply", func(r *Raced) { r.Closed.At = ms(230) }},
		{"closed before the reply, a packet missed", "INVALID", "1 missed", func(r *Raced) { r.Closed.At, r.BackendErr = ms(230), errors.New("1 missed") }},
		{"closed before the reply, a packet missed later", "FAIL", "before RTPengine's reply", func(r *Raced) { numbered(r); r.Closed.At = ms(230) }},
		{"closed before the reply, the capture's first packet missed", "INVALID", "1 missed", func(r *Raced) {
			numbered(r)
			r.Backend[0].Messages, r.Closed.At = r.Backend[0].Messages[1:], ms(230)
			// RTPengine's reply to the missed command does not show it.
			r.Backend[1].Messages = slices.Insert(r.Backend[1].Messages, 0, ngstream.Message{Cookie: "e-1", Value: map[string]any{"result": "ok"}})
		}},
		{"closed in the reply's millisecond", "PASS", "", func(r *Raced) {
			r.Backend[1].Messages[0].At = ms(240).Add(600 * time.Microsecond)
			r.Closed.At = ms(240)
		}},
		{"closed in the reply's millisecond, too early by the wait", "INVALID", "order undecided", func(r *Raced) {
			r.Backend[1].Messages[0].At = ms(240).Add(600 * time.Microsecond)
			r.Closed.At, r.Closed.waited = ms(240), 50*time.Millisecond
		}},
		{"closed exactly before the reply, in its millisecond", "FAIL", "before RTPengine's reply", func(r *Raced) {
			r.Backend[1].Messages[0].At = ms(240).Add(600 * time.Microsecond)
			r.Closed.At, r.Closed.exact = ms(240).Add(300*time.Microsecond), true
		}},
		{"closed exactly at the reply", "INVALID", "microsecond of RTPengine's reply, order undecided", func(r *Raced) {
			r.Backend[1].Messages[0].At = ms(240).Add(600 * time.Microsecond)
			r.Closed.At, r.Closed.exact = r.Backend[1].Messages[0].At, true
		}},
		{"closed exactly after the reply, in its millisecond", "PASS", "", func(r *Raced) {
			r.Backend[1].Messages[0].At = ms(240).Add(600 * time.Microsecond)
			r.Closed.At, r.Closed.exact, r.Closed.waited = ms(240).Add(700*time.Microsecond), true, 50*time.Millisecond
		}},
		{"closed a millisecond before the reply", "FAIL", "before RTPengine's reply", func(r *Raced) {
			r.Closed.At = ms(239)
		}},
		{"other command", "FAIL", "sent RTPengine start recording", func(r *Raced) { r.Backend[0].Messages[2].Value["command"] = "start recording" }},
		{"load limit", "FAIL", "load limit", func(r *Raced) {
			r.Backend[1].Messages[0].Value["error-reason"] = "Parallel session limit reached (load limit)"
		}},
		{"other command, a packet missed", "FAIL", "sent RTPengine start recording", func(r *Raced) {
			r.Backend[0].Messages[2].Value["command"], r.BackendErr = "start recording", errors.New("1 missed")
		}},
		{"load limit, a packet missed", "FAIL", "load limit", func(r *Raced) {
			r.Backend[1].Messages[0].Value["error-reason"], r.BackendErr = "Parallel session limit reached (load limit)", errors.New("1 missed")
		}},
		{"session limit", "FAIL", "--max-sessions=10", func(r *Raced) { r.Argv = append(r.Argv, "--max-sessions=10") }},
		{"CLI listener", "FAIL", "--listen-cli=127.0.0.1:9900", func(r *Raced) { r.Argv = append(r.Argv, "--listen-cli=127.0.0.1:9900") }},
		{"not sent", "INVALID", "not sent", func(r *Raced) {
			r.Gate[1].Payload = ng("k3", "result", "error", "error-reason", "NG request not sent within 500ms")
		}},
		{"re-offer after the close", "PASS", "", newOffer("x1", "e-9")},
		{"gate.pcap unreadable", "INVALID", "captures: gate", func(r *Raced) { r.Gate, r.GateErr = nil, errors.New("gate.pcap: cut") }},
		{"sealed early, a packet lost", "FAIL", "sealed before x1", func(r *Raced) {
			r.Journal[0], r.Journal[1], r.GateErr = r.Journal[1], r.Journal[0], errors.New("1 dropped")
		}},
		{"X's delete lost", "INVALID", "1 dropped", func(r *Raced) { r.Journal[0].ID, r.GateErr = "r0", errors.New("1 dropped") }},
		{"new call after the close, no argv", "FAIL", "first offer of c9", func(r *Raced) { newOffer("c9", "e-9")(r); r.Argv = nil }},
		{"sealed early", "FAIL", "sealed before x1", func(r *Raced) { r.Journal[0].Kind, r.Journal[1].Kind = journal.Seal, journal.Reply }},
		{"not held, new call after the close", "FAIL", "first offer of c9", func(r *Raced) { r.Hold = nil; newOffer("c9", "e-9")(r) }},
		// Held past the deadline, the gate deletes X itself.
		{"X's tombstone cleared", "INVALID", "outcome unknown", func(r *Raced) {
			r.Gate[1].Payload = ng("k3", "result", "error", "error-reason", "no NG reply within 500ms, outcome unknown")
			r.Journal = []journal.Record{{Kind: journal.Request, ID: "o3", CallID: "x1"}, {Kind: journal.Unknown, ID: "o3", CallID: "x1"},
				{Kind: journal.TombstoneSet, CallID: "x1"}, {Kind: journal.TombstoneClear, CallID: "x1"}, {Kind: journal.Seal}}
		}},
		{"X's tombstone cleared after the seal", "FAIL", "sealed before x1", func(r *Raced) {
			r.Journal = []journal.Record{{Kind: journal.TombstoneSet, CallID: "x1"}, {Kind: journal.Seal}, {Kind: journal.TombstoneClear, CallID: "x1"}}
		}},
		{"another tombstone cleared", "FAIL", "sealed before x1", func(r *Raced) {
			r.Journal = []journal.Record{{Kind: journal.TombstoneSet, CallID: "x1"}, {Kind: journal.TombstoneClear, CallID: "c0"}, {Kind: journal.Seal}}
		}},
		{"X dropped by RTPengine", "PASS", "", func(r *Raced) { gone(r, journal.Dropped); queried(r, "x1") }},
		{"X gone after its delete", "PASS", "", func(r *Raced) { gone(r, journal.Gone); queried(r, "x1") }},
		{"X dropped, no query for it", "FAIL", "never answered that to a query", func(r *Raced) { gone(r, journal.Dropped) }},
		{"X gone, no query for it", "FAIL", "never answered that to a query", func(r *Raced) { gone(r, journal.Gone) }},
		{"X dropped, only another call queried", "FAIL", "never answered that to a query", func(r *Raced) { gone(r, journal.Dropped); queried(r, "c0") }},
		{"X dropped, the query lost", "INVALID", "backend 1 dropped", func(r *Raced) { gone(r, journal.Dropped); r.BackendErr = errors.New("1 dropped") }},
		{"X not held and refused", "INVALID", "not between", func(r *Raced) {
			r.Hold, r.Gate, r.Journal = nil, r.Gate[:1], r.Journal[1:]
			r.Backend[0].Messages, r.Backend[1].Messages = r.Backend[0].Messages[:1], nil
		}},
		{"sealed early, no backend.pcap", "FAIL", "sealed before x1", func(r *Raced) {
			r.Journal[0], r.Journal[1], r.Backend, r.BackendErr = r.Journal[1], r.Journal[0], nil, errors.New("backend.pcap: missing")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := raced()
			tc.mod(&r)
			v, reasons := verdict(m11(r)...)
			if v != tc.verdict || tc.reason != "" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
		})
	}
}

// Without R's admission closed line its cookie and time are unknown:
// m11-held and m11-one-point void, and no offer fails on cookie 0.
func TestM11NoClose(t *testing.T) {
	r := raced()
	r.Closed.At, r.Closed.sent = time.Time{}, 0
	want := []string{"m11-held void", "m11-one-point void"}
	if got := kinds([]g1.Observation{M11Held(r), M11OnePoint(r)}); !slices.Equal(got, want) {
		t.Errorf("observations %q, want %q", got, want)
	}
}

// A kind run of M11 that passed, in testdata/m11: every observation holds
// but gatefault-image, which the test binary voids. R's block quarantined
// voids m11-held. RTPengine with a session limit fails m11-one-point, and
// an argv that is not RTPengine's voids it.
// Without gate.pcap, its counts or backend.pcap, or with a gate.pcap that
// is cut or lost packets, m11-held voids, as it does without a whole list
// in quarantines.json. Without another file M11 reads,
// or with R's admission closed line unreadable, it returns an error.
func TestM11KindRun(t *testing.T) {
	t.Parallel()
	write := func(name, s string) func(string) error {
		return func(dir string) error { return os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644) }
	}
	remove := func(name string) func(string) error {
		return func(dir string) error { return os.Remove(filepath.Join(dir, name)) }
	}
	// counted gives the capture's tcpdump other counts.
	counted := func(name string, captured, dropped int) func(string) error {
		return write(name+".stderr", fmt.Sprintf("tcpdump: listening on any\n%d packets captured\n%d packets received by filter\n%d packets dropped by kernel\n",
			captured, captured+dropped, dropped))
	}
	// closedAs makes R's admission closed line one that breaks the rule, and
	// cuts the last 3 bytes of backend.pcap.
	closedAs := func(from, to string) func(string) error {
		return func(dir string) error {
			rewrite(t, filepath.Join(dir, "relay-R.log"), from, to)
			return os.Truncate(filepath.Join(dir, "backend.pcap"), 26954)
		}
	}
	for _, tc := range []struct {
		name           string
		mod            func(dir string) error
		held, onePoint string
	}{
		{"passed", func(string) error { return nil }, "m11-held holds", "m11-one-point holds"},
		{"quarantined", write("quarantines.json", `{"kind": "List", "items": [{"spec": {"node": "dravoip-g1-g2-gatefault-worker", "block": "ep-8ba580594128211b027558a1"}}]}`),
			"m11-held void", "m11-one-point holds"},
		{"no quarantines.json", remove("quarantines.json"), "m11-held void", "m11-one-point holds"},
		{"quarantines.json without items", write("quarantines.json", "{}"), "m11-held void", "m11-one-point holds"},
		{"quarantines.json with null items", write("quarantines.json", `{"items": null}`), "m11-held void", "m11-one-point holds"},
		{"new call after the close, quarantines.json without items", func(dir string) error {
			rewrite(t, filepath.Join(dir, "relay-R.log"), "sent=1 ", "sent=0 ")
			return write("quarantines.json", "{}")(dir)
		}, "m11-held void", "m11-one-point fail"},
		{"session limit", write("rtpengine-argv", "rtpengine --max-sessions=10\n"), "m11-held holds", "m11-one-point fail"},
		{"argv cut in the session limit", write("rtpengine-argv", "rtpengine --listen-ng=127.0.0.1:2223 --max-ses"), "m11-held holds", "m11-one-point void"},
		{"session limit, argv cut", write("rtpengine-argv", "rtpengine --max-sessions=10 --listen-n"), "m11-held holds", "m11-one-point fail"},
		{"empty argv", write("rtpengine-argv", ""), "m11-held holds", "m11-one-point void"},
		{"another argv", write("rtpengine-argv", "voip-relay --node=worker-a\n"), "m11-held holds", "m11-one-point void"},
		{"no gate.pcap", remove("gate.pcap"), "m11-held void", "m11-one-point holds"},
		// 3 bytes short of the capture's 9887.
		{"gate.pcap cut", func(dir string) error { return os.Truncate(filepath.Join(dir, "gate.pcap"), 9884) }, "m11-held void", "m11-one-point holds"},
		{"no gate.pcap.stderr", remove("gate.pcap.stderr"), "m11-held void", "m11-one-point holds"},
		{"gate.pcap dropped packets", counted("gate.pcap", 10, 2), "m11-held void", "m11-one-point holds"},
		{"gate.pcap lost its last record", counted("gate.pcap", 11, 0), "m11-held void", "m11-one-point holds"},
		{"no backend.pcap", remove("backend.pcap"), "m11-held void", "m11-one-point holds"},
		{"backend.pcap dropped packets", counted("backend.pcap", 141, 2), "m11-held void", "m11-one-point holds"},
		{"new call after the close, backend.pcap cut", closedAs("sent=1 ", "sent=0 "), "m11-held void", "m11-one-point fail"},
		{"closed before the reply, backend.pcap cut", closedAs("at=2026-12-25T09:01:54.542354Z", "at=2026-12-25T09:01:54.463000Z"), "m11-held void", "m11-one-point fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := kindRun(t, "m11")
			if err := tc.mod(dir); err != nil {
				t.Fatal(err)
			}
			obs, err := M11(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"gatefault-hits holds", tc.held, tc.onePoint, "gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
			if got := kinds(obs); !slices.Equal(got, want) {
				t.Errorf("observations %q, want %q", got, want)
			}
			if s := fmt.Sprint(obs[1].Reasons); strings.Contains(s, filepath.Join(dir, "quarantines.json")) {
				t.Errorf("m11-held names the run's directory: %s", s)
			}
		})
	}
	for _, f := range []string{"x-call-id", "hold.log", "r-epoch", "relay-R.log", "rtpengine-argv", "r-block", "leaked-faults"} {
		dir := kindRun(t, "m11")
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		if _, err := M11(dir); err == nil {
			t.Errorf("M11 without %s: no error", f)
		}
	}
	pod := kindRun(t, "m11")
	if err := os.Remove(filepath.Join(pod, "relay-pod.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := M11(pod); err != nil || !slices.Contains(kinds(obs), "gatefault-pod void") || !slices.Contains(kinds(obs), "m11-one-point holds") {
		t.Errorf("M11 without relay-pod.json: %q, %v; want gatefault-pod void and m11-one-point holds", kinds(obs), err)
	}
	dir := kindRun(t, "m11")
	name := filepath.Join(dir, "relay-R.log")
	b, err := os.ReadFile(name)
	if err != nil || !strings.Contains(string(b), "waited=81.671187ms") {
		t.Fatalf("relay-R.log: %v, want R's admission closed line", err)
	}
	if err := os.WriteFile(name, []byte(strings.Replace(string(b), "waited=81.671187ms", "waited=81.6x", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := M11(dir); err == nil {
		t.Error("M11 with R's admission closed line unreadable: no error")
	}
}
