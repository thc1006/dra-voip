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

package analysis_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
)

func sample() analysis.Analysis {
	at := time.Date(2026, 12, 8, 12, 0, 5, 123456789, time.UTC)
	end := analysis.EndMarker(judge.EndMarker{Status: judge.EndLocated, Second: 19, Pos: 152080})
	delay := analysis.Delay(judge.Delay{Least: 3900, Most: 4100, Maybe: true})
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	return analysis.Analysis{
		RunID: "20261208T133856Z-b34d",
		Events: []analysis.Event{{ID: "inj-1", Kind: "port-block", EMin: at, EMax: at.Add(500 * time.Microsecond),
			Recordings: []analysis.EventFrame{{Recording: "ua-b/out/rec.wav", Lo: 39840, Hi: 40000, LoAnchor: 812, HiAnchor: -1}}}},
		Directions: []analysis.Direction{{Direction: d, TransitMaxMs: 1.5, SentOnly: 1, W0MinusBoundMs: 4.25, FirstRTPOffsetMs: 31,
			LengthMinusDisconnectMs: -0.5, RTPGapFrom: at, RTPGapTo: at.Add(300 * time.Millisecond),
			Arrival: analysis.Column{Clear: 998, Violation: 1}, Delivery: analysis.Column{Clear: 999},
			ReceivingVM: "not covered", EndMarker: &end,
			Tail:     &analysis.Tail{Frame: 44960, Derived: true, Anchor: 815, Delay: &delay, AnchorGapLowerMs: 380.5, AnchorGapUpperMs: 405},
			Coverage: &analysis.Coverage{Participating: 120, Nominal: 160, SubOnly: 9600, Unchecked: 2400, LongestUnchecked: 800},
			Frames:   []analysis.Frame{{Seq: 7, Timestamp: 1120, Half: 1, Method: "bracketed", Pos: 1200, Lo: 1180, Hi: 1260}}}},
		Judgments: []judge.Judgment{{ID: "j1", Direction: d, Kind: judge.NegativeArrival, Result: judge.Fail,
			Reasons: []string{judge.AcceptanceDDir.Reason("1 packet late")}, Evidence: []string{"capture/bridge.pcap"},
			EvidenceFrom: at, EvidenceTo: at.Add(time.Second), Notes: []string{"n"},
			Parse: []judge.Parse{{Path: "capture/bridge.pcap", UnparsedSIP: 1}}}},
		RelayErrors: []analysis.RelayErrors{{CallID: "c1", Relay: "relay-1", RTP: 50, RTCP: 3}},
	}
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := sample()
	if err := analysis.Write(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := analysis.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
	first, _ := os.ReadFile(filepath.Join(dir, analysis.File))
	if err := analysis.Write(dir, got); err != nil {
		t.Fatal(err)
	}
	if second, _ := os.ReadFile(filepath.Join(dir, analysis.File)); string(second) != string(first) {
		t.Errorf("second write differs:\n%s\nwant\n%s", second, first)
	}
	for _, key := range []string{`"callID": "c1"`, `"kind": "negative-arrival"`, `"unparsedSIP": 1`, `"evidenceFrom": "2026-12-08T12:00:05.123456789Z"`,
		`"second": 19`, `"pos": 152080`, `"possiblyOver": true`, `"anchorGapUpperMs": 405`,
		`"longestUncheckedFrames": 800`, `"method": "bracketed"`, `"anchor": 815`, `"timestamp": 1120`, `"half": 1`} {
		if !strings.Contains(string(first), key) {
			t.Errorf("%s has no %s", analysis.File, key)
		}
	}
}

func TestReadStrict(t *testing.T) {
	dir := t.TempDir()
	if err := analysis.Write(dir, sample()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, analysis.File))
	for _, tc := range []struct{ name, from, to string }{
		{"an unknown key", `"runID"`, `"extra": 1, "runID"`},
		{"a missing key", `"receivingVM": "not covered",`, ``},
		{"data after the object", "}\n", "}\n{}"},
		{"not as written", `"kind": "port-block"`, `"kind":"port-block"`},
	} {
		if !strings.Contains(string(b), tc.from) {
			t.Fatalf("%s: %q not in the file", tc.name, tc.from)
		}
		if err := os.WriteFile(filepath.Join(dir, analysis.File), []byte(strings.Replace(string(b), tc.from, tc.to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := analysis.Read(dir); err == nil {
			t.Errorf("%s: read without error", tc.name)
		}
	}
}

func TestCoverageOf(t *testing.T) {
	r := grid.PassResult{Result: "void", Participating: 18, Nominal: 160, WithPeer: 18, SubOnly: 320, Unchecked: 1200, LongestUnchecked: 700}
	if got, want := *analysis.CoverageOf(r), (analysis.Coverage{Participating: 18, Nominal: 160, SubOnly: 320, Unchecked: 1200, LongestUnchecked: 700}); got != want {
		t.Errorf("CoverageOf = %+v, want %+v", got, want)
	}
}

func TestFrames(t *testing.T) {
	// The same sequence number 65536 packets apart, 22 minutes of audio.
	recv := align.Stream{Pkts: []align.Pkt{{Seq: 65535, TS: 160}, {Seq: 65535, TS: 160 + 65536*160}}}
	placed := []align.Placed{
		{Pkt: 0, Frame: 0, Method: align.Exact, Pos: 100, Lo: 100, Hi: 100},
		{Pkt: 0, Frame: 1, Method: align.Correlated, Pos: 180, Lo: 180, Hi: 180},
		{Pkt: 1, Frame: 0, Method: align.Bracketed, Pos: 270, Lo: 260, Hi: 340},
		{Pkt: 1, Frame: 1, Method: align.Unplaced, Pos: -1, Lo: -1, Hi: -1},
	}
	want := []analysis.Frame{
		{Seq: 65535, Timestamp: 160, Half: 0, Method: "exact", Pos: 100, Lo: 100, Hi: 100},
		{Seq: 65535, Timestamp: 160, Half: 1, Method: "correlated", Pos: 180, Lo: 180, Hi: 180},
		{Seq: 65535, Timestamp: 10485920, Half: 0, Method: "bracketed", Pos: 270, Lo: 260, Hi: 340},
		{Seq: 65535, Timestamp: 10485920, Half: 1, Method: "unplaced", Pos: -1, Lo: -1, Hi: -1},
	}
	if got := analysis.Frames(recv, placed); !reflect.DeepEqual(got, want) {
		t.Errorf("Frames = %+v, want %+v", got, want)
	}
}

func TestCount(t *testing.T) {
	vs := []judge.PacketVerdict{{Verdict: judge.Clear}, {Verdict: judge.Violation}, {Verdict: judge.Clear}, {Verdict: judge.Uncertain}}
	if got, want := analysis.Count(vs), (analysis.Column{Clear: 2, Uncertain: 1, Violation: 1}); got != want {
		t.Errorf("Count = %+v, want %+v", got, want)
	}
}
