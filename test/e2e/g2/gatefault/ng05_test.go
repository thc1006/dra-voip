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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// killed returns an NG05 run that passes: RTPengine killed at 1 s, gone,
// then X's offer released and written into the dead connection, which
// RTPengine's kernel resets.
func killed() Killed {
	gate, rtp := netip.MustParseAddrPort("127.0.0.1:40000"), netip.MustParseAddrPort("127.0.0.1:2223")
	return Killed{
		Point: "gate/offer-admitted",
		Call:  "x1",
		Segments: []capture.TCP{
			{At: ms(10), Src: gate, Dst: rtp, Seq: 100, ACK: true, Payload: make([]byte, 10)},
			{At: ms(11), Src: rtp, Dst: gate, Seq: 900, Ack: 110, ACK: true, Payload: make([]byte, 8)},
			{At: ms(1001), Src: rtp, Dst: gate, Seq: 908, Ack: 110, ACK: true, FIN: true},
			{At: ms(1200), Src: gate, Dst: rtp, Seq: 110, Ack: 909, ACK: true, Payload: make([]byte, 30)},
			{At: ms(1201), Src: rtp, Dst: gate, Seq: 909, RST: true},
		},
		Port: 2223,
		Hold: []HoldEvent{{t0, "hit gate/offer-admitted"}, {ms(1000), "killed 4242"}, {ms(1100), "gone 4242"},
			{ms(1199), "released gate/offer-admitted"}},
		Journal: []journal.Record{{Seq: 1, Kind: journal.Request, ID: "h-2-11-o", CallID: "x1"}, {Seq: 2, Kind: journal.Unknown, ID: "h-2-11-o", CallID: "x1"},
			{Seq: 3, Kind: journal.TombstoneSet, ID: "h-2-11-o", CallID: "x1"}, {Seq: 4, Kind: journal.Terminated, Result: "gate: NG backend: EOF"}},
		Started: 1,
		Kept:    lost().Kept,
	}
}

// pastHalf adds 2^31 to the gate's sequence numbers, as a random ISN does
// in about half of the runs, and to what RTPengine's side acknowledges.
// Its RST carries no ACK and keeps Ack 0.
func pastHalf(k *Killed) {
	for i, s := range k.Segments {
		switch {
		case s.Dst.Port() == k.Port:
			k.Segments[i].Seq += 1 << 31
		case s.ACK:
			k.Segments[i].Ack += 1 << 31
		}
	}
}

// control makes k a control run: R answered X, then the helper killed
// RTPengine without a hit and released nothing.
func (k *Killed) control() {
	k.Hit, k.Hold, k.Journal[1].Kind = noHit(), k.Hold[1:len(k.Hold)-1], journal.Reply
}

// unkilled makes k a run whose helper released X's offer without the kill:
// RTPengine answered it and R runs on.
func (k *Killed) unkilled() {
	k.Hold = slices.DeleteFunc(k.Hold, func(e HoldEvent) bool {
		return strings.HasPrefix(e.What, "killed ") || strings.HasPrefix(e.What, "gone ")
	})
	k.Journal = []journal.Record{k.Journal[0], {Seq: 2, Kind: journal.Reply, ID: k.Journal[0].ID, CallID: k.Call, Result: "ok"}}
	k.Relay.State.Terminated, k.Quarantines = nil, nil
}

func ng05(k Killed) []g1.Observation {
	k.Hit = hitFirst(k.Hit, k.Journal, k.JournalCut, k.Call)
	return k.rows()
}

func TestNG05(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(k *Killed)
	}{
		{"killed", "PASS", "", func(*Killed) {}},
		{"alive at the release", "INVALID", "not seen gone", func(k *Killed) { k.Hold[2].At = t0.Add(1300 * time.Millisecond) }},
		{"gone before the kill", "INVALID", "not seen gone", func(k *Killed) { k.Hold[2].At = ms(900) }},
		{"no kill", "INVALID", "killed false", func(k *Killed) { k.Hold = k.Hold[:1] }},
		{"no release", "INVALID", "the release false", func(k *Killed) { k.Hold = k.Hold[:3] }},
		// The hold outlasted the backend deadline, so the gate closed before
		// writing, and RTPengine's side acknowledged the FIN.
		{"nothing written", "INVALID", "wrote nothing", func(k *Killed) {
			k.Segments[3].Payload, k.Segments[3].FIN = nil, true
			k.Segments[4].RST, k.Segments[4].ACK, k.Segments[4].Ack = false, true, 111
		}},
		{"written before the release", "INVALID", "wrote nothing", func(k *Killed) { k.Segments[3].At = t0.Add(1150 * time.Millisecond) }},
		{"reconnected", "FAIL", "a SYN from", func(k *Killed) {
			k.Segments = append(k.Segments, capture.TCP{At: t0.Add(1300 * time.Millisecond), Src: netip.MustParseAddrPort("127.0.0.1:40001"),
				Dst: netip.MustParseAddrPort("127.0.0.1:2223"), SYN: true})
		}},
		{"reconnected, a packet lost", "FAIL", "a SYN from", func(k *Killed) {
			k.Segments[4].SYN, k.Segments[4].Src, k.Segments[4].Dst = true, k.Segments[3].Src, k.Segments[3].Dst
			k.SegmentsErr = errors.New("1 dropped")
		}},
		{"other connection, a packet lost", "INVALID", "1 dropped", func(k *Killed) {
			k.Segments[3].Src, k.SegmentsErr = netip.MustParseAddrPort("127.0.0.1:40001"), errors.New("1 dropped")
		}},
		{"RTPengine answered", "FAIL", "RTPengine's side sent 8 bytes", func(k *Killed) { k.Segments[4].Payload = make([]byte, 8) }},
		{"acknowledged", "FAIL", "acknowledged the gate's bytes", func(k *Killed) { k.Segments[4].ACK, k.Segments[4].Ack = true, 140 }},
		{"other connection", "FAIL", "another connection", func(k *Killed) { k.Segments[3].Src = netip.MustParseAddrPort("127.0.0.1:40001") }},
		{"idle before the kill", "PASS", "", func(k *Killed) { k.Segments = k.Segments[2:] }},
		{"idle before the kill, other connection", "FAIL", "another connection", func(k *Killed) {
			k.Segments = k.Segments[2:]
			k.Segments[1].Src = netip.MustParseAddrPort("127.0.0.1:40001")
		}},
		{"another connection before RTPengine was gone", "FAIL", "another connection", func(k *Killed) {
			k.Segments[3].Src = netip.MustParseAddrPort("127.0.0.1:40001")
			early := k.Segments[3]
			early.At = ms(1050)
			k.Segments = slices.Insert(k.Segments, 3, early)
		}},
		{"idle before the kill, two connections closed", "FAIL", "another connection", func(k *Killed) {
			other := k.Segments[2]
			other.At, other.Dst = ms(1002), netip.MustParseAddrPort("127.0.0.1:40001")
			k.Segments = slices.Insert(k.Segments[2:], 1, other)
			k.Segments[2].Src = other.Dst
		}},
		{"no segment before RTPengine was gone", "INVALID", "does not show the gate's connection", func(k *Killed) { k.Segments = k.Segments[3:] }},
		{"reply journaled", "FAIL", "Reply for x1", func(k *Killed) { k.Journal[1].Kind = journal.Reply }},
		{"journal cut", "INVALID", "journal cut", func(k *Killed) { k.JournalCut = errJournalCut }},
		{"reply journaled, journal cut", "INVALID", "may have hit an offer after the first of call x1", func(k *Killed) {
			k.Journal[1].Kind, k.Journal, k.JournalCut = journal.Reply, k.Journal[:2], errJournalCut
		}},
		{"reply journaled, journal cut, container running", "FAIL", "R's relay container did not end", func(k *Killed) {
			k.Journal[1].Kind, k.Journal, k.JournalCut = journal.Reply, k.Journal[:2], errJournalCut
			k.Relay.State.Terminated = nil
		}},
		{"reply journaled, journal cut after its end", "FAIL", "Reply for x1", func(k *Killed) { k.Journal[1].Kind, k.JournalCut = journal.Reply, errJournalCut }},
		{"X unknown", "INVALID", unknownX, func(k *Killed) { k.Call = "" }},
		{"X unknown, second RTPengine", "FAIL", "2 rtpengine started", func(k *Killed) { k.Call, k.Started = "", 2 }},
		{"journal without X", "INVALID", "no request of x1", func(k *Killed) {
			for i := range k.Journal[:3] {
				k.Journal[i].CallID = "x2"
			}
		}},
		{"empty journal", "INVALID", "no request of x1", func(k *Killed) { k.Journal = nil }},
		{"journal without X, no quarantine", "FAIL", "no BlockQuarantine", func(k *Killed) { k.Journal, k.Quarantines = nil, nil }},
		{"second RTPengine", "FAIL", "2 rtpengine started", func(k *Killed) { k.Started = 2 }},
		{"backend.pcap unreadable", "INVALID", "backend.pcap ends inside a record", func(k *Killed) {
			k.Segments, k.SegmentsErr = nil, errors.New("backend.pcap ends inside a record")
		}},
		{"acknowledged nothing new", "PASS", "", func(k *Killed) { k.Segments[4].ACK, k.Segments[4].Ack = true, 110 }},
		{"gate sequence past 2^31", "PASS", "", pastHalf},
		{"no RTPengine start in the log", "INVALID", "no rtpengine started line", func(k *Killed) { k.Started = 0 }},
		{"R's log cut", "INVALID", "relay-R.log: the log ends", func(k *Killed) { k.Cut = g1.LogCut([]byte("time=x")) }},
		{"second RTPengine in a log cut", "FAIL", "2 rtpengine started", func(k *Killed) { k.Started, k.Cut = 2, g1.LogCut([]byte("time=x")) }},
		{"no quarantine", "FAIL", "no BlockQuarantine", func(k *Killed) { k.Quarantines = nil }},
		{"container running", "FAIL", "R's relay container did not end", func(k *Killed) { k.Relay.State.Terminated = nil }},
		{"released without the kill", "INVALID", "killed false", (*Killed).unkilled},
		{"answered before RTPengine was gone", "INVALID", "not seen gone", func(k *Killed) {
			k.Hold[2].At, k.Journal[1].Kind = ms(1300), journal.Reply
		}},
		{"hold.log cut after the hit, reply journaled", "INVALID", "killed false", func(k *Killed) { k.unkilled(); k.Hold = k.Hold[:1] }},
		{"hold.log cut before the release, reply journaled", "FAIL", "Reply for x1", func(k *Killed) { k.Hold, k.Journal[1].Kind = k.Hold[:3], journal.Reply }},
		{"no hit", "INVALID", "fault-hits.log has []", (*Killed).control},
		{"no hit, container running", "FAIL", "R's relay container did not end", func(k *Killed) { k.control(); k.Relay.State.Terminated = nil }},
		{"no hit, R runs on", "FAIL", "R's relay container did not end", func(k *Killed) {
			k.control()
			k.Journal, k.Relay.State.Terminated = k.Journal[:2], nil
		}},
		{"no hit, no kill, container running after the termination", "FAIL", "R's relay container did not end", func(k *Killed) {
			k.control()
			k.Hold, k.Relay.State.Terminated = nil, nil
		}},
		{"no hit, block given out", "FAIL", "claim relay-4-claim got b1", func(k *Killed) { k.control(); k.given() }},
		{"no hits file, block given out", "FAIL", "claim relay-4-claim got b1", func(k *Killed) { k.Hit = noHit(); k.given() }},
		{"no hits file, reply journaled", "FAIL", "Reply for x1", func(k *Killed) { k.Hit, k.Journal[1].Kind = noHit(), journal.Reply }},
		{"no hits file, reply journaled, journal cut", "INVALID", "nothing shows the fault", func(k *Killed) {
			k.Hit, k.Journal[1].Kind, k.Journal, k.JournalCut = noHit(), journal.Reply, k.Journal[:2], errJournalCut
		}},
		{"no hits file, journal cut, block given out", "FAIL", "claim relay-4-claim got b1", func(k *Killed) {
			k.Hit, k.Journal, k.JournalCut = noHit(), k.Journal[:2], errJournalCut
			k.given()
		}},
		{"no hits file, no hit in hold.log, a later reply", "FAIL", "Reply for x1", func(k *Killed) {
			k.Hit, k.Hold = noHit(), k.Hold[1:]
			k.Journal[2] = journal.Record{Seq: 3, Kind: journal.Reply, ID: "h-3-11-o", CallID: "x1", Result: "ok"}
		}},
		{"no hit, second RTPengine", "FAIL", "2 rtpengine started", func(k *Killed) { k.Hit, k.Started = noHit(), 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := killed()
			tc.mod(&k)
			v, reasons := verdict(ng05(k)...)
			if v != tc.verdict || tc.reason != "" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
			if got := fmt.Sprint(NG05Ended(k).Reasons); k.Cut != nil && !strings.Contains(got, "relay-R.log: the log ends") {
				t.Errorf("NG05Ended() = %s, want why the log is not whole", got)
			}
		})
	}
}

// A write on another connection fails ng05-no-stale-command; it is not the
// write ng05-written looks for.
func TestNG05WrittenOtherConnection(t *testing.T) {
	k := killed()
	k.Segments[3].Src = netip.MustParseAddrPort("127.0.0.1:40001")
	if o := written("ng05-written", k); o.Result != "void" {
		t.Errorf("ng05-written %s, want void", o.Result)
	}
}

// Without the kill in hold.log or without the capture, ng05-written holds
// and leaves the verdict to ng05-held or ng05-no-stale-command.
func TestNG05WrittenUnjudged(t *testing.T) {
	for name, mod := range map[string]func(k *Killed){
		"no kill":    func(k *Killed) { k.Hold = slices.Delete(k.Hold, 1, 2) },
		"no capture": func(k *Killed) { k.Segments, k.SegmentsErr = nil, errors.New("no backend.pcap") },
	} {
		k := killed()
		mod(&k)
		if o := written("ng05-written", k); o.Result != "holds" {
			t.Errorf("%s: ng05-written %s, want holds", name, o.Result)
		}
	}
}

// A kind run of NG05 that passed: every observation holds from its files,
// but gatefault-image, which the test binary voids. With kubelet's error in
// place of R's log's last line, ng05-ended is void too.
func TestNG05KindRun(t *testing.T) {
	dir := kindRun(t, "ng05")
	for _, ended := range []string{"holds", "void"} {
		obs, err := NG05(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"gatefault-hits holds", "ng05-held holds", "ng05-written holds", "ng05-no-stale-command holds",
			"ng05-ended " + ended, "ng05-quarantined holds", "gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
		if got := kinds(obs); !slices.Equal(got, want) {
			t.Errorf("observations %q, want %q", got, want)
		}
		log := filepath.Join(dir, "relay-R.log")
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b[:bytes.LastIndexByte(b[:len(b)-1], '\n')+1], `failed to read log file "0.log": input/output error`...)
		if err := os.WriteFile(log, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
