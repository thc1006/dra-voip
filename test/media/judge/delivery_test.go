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

package judge_test

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

var (
	toRelay = judge.Sight{Point: "bridge", Dst: relayA}
	toB     = judge.Sight{Point: "bridge", Dst: bRTP}
)

// pair returns ua-a's packet seq to the relay captured at up ms and the
// relay's copy to ua-b captured at down ms; a negative time leaves that
// capture out.
func pair(seq uint16, up, down int) []rtp.Leg {
	var legs []rtp.Leg
	if up >= 0 {
		legs = append(legs, rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: aRTP, Dst: relayA, SSRC: 7},
			Packets: []rtp.Packet{{At: msAt(up), Seq: seq, Timestamp: 160 * uint32(seq)}}})
	}
	if down >= 0 {
		legs = append(legs, rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: relayB, Dst: bRTP, SSRC: 7},
			Packets: []rtp.Packet{{At: msAt(down), Seq: seq, Timestamp: 160 * uint32(seq)}}})
	}
	return legs
}

// TestDelivery places each packet's passage between its capture on the
// way to the relay and its capture after it, against the injection from
// 8 s to 8.002 s.
func TestDelivery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		up, down int
		want     judge.Verdict
	}{
		{"passed before the injection", 7990, 7999, judge.Clear},
		{"a leak arriving late", 8003, 9000, judge.Violation},
		{"a leak arriving within the transit bound", 8003, 8004, judge.Violation},
		{"up before E_min, down after it", 7999, 8001, judge.Uncertain},
		{"overlapping the injection", 8001, 8010, judge.Uncertain},
		{"up at E_max", 8002, 8010, judge.Uncertain},
		{"down at E_min", 7990, 8000, judge.Uncertain},
		{"unpaired after E_min", -1, 8010, judge.Uncertain},
		{"unpaired before E_min", -1, 7990, judge.Clear},
	} {
		got := judge.Delivery(pair(3, tc.up, tc.down), toRelay, judge.Sight{}, toB, inj)
		if len(got) != 1 || got[0].Verdict != tc.want {
			t.Errorf("%s: %+v, want one packet %s", tc.name, got, tc.want)
			continue
		}
		if wantUp := tc.up >= 0; got[0].Up.IsZero() == wantUp || wantUp && got[0].Up != msAt(tc.up) {
			t.Errorf("%s: up %v, want %d ms", tc.name, got[0].Up, tc.up)
		}
	}
}

// TestDeliverySenderEvidence leaves out ua-a's packets that reached the
// injection point and went no further: they show that it kept sending.
func TestDeliverySenderEvidence(t *testing.T) {
	legs := append(pair(1, 7990, 7999), pair(2, 8500, -1)...)
	got := judge.Delivery(legs, toRelay, judge.Sight{}, toB, inj)
	if len(got) != 1 || got[0].Seq != 1 || got[0].Verdict != judge.Clear {
		t.Errorf("verdicts %+v, want seq 1 alone, clear", got)
	}
}

// TestDeliveryPastInjectionPoint takes ua-a's packet seen past the
// injection point, at the relay's capture point, as the end of its
// passage too.
func TestDeliveryPastInjectionPoint(t *testing.T) {
	past := judge.Sight{Point: "worker", Dst: relayA}
	for _, tc := range []struct {
		name string
		at   int
		want judge.Verdict
	}{
		{"past it before E_min", 7999, judge.Clear},
		{"past it after E_min", 8001, judge.Uncertain},
	} {
		legs := append(pair(3, 7998, 8005), rtp.Leg{Key: rtp.Key{CapturePoint: "worker", Src: aRTP, Dst: relayA, SSRC: 7},
			Packets: []rtp.Packet{{At: msAt(tc.at), Seq: 3, Timestamp: 480}}})
		if got := judge.Delivery(legs, toRelay, past, toB, inj); len(got) != 1 || got[0].Verdict != tc.want {
			t.Errorf("%s: %+v, want one packet %s", tc.name, got, tc.want)
		}
	}
}
