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
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// inj is an injection from 8 s to 8.002 s.
var inj = judge.Interval{From: msAt(8000), To: msAt(8002)}

// arrivingAt returns a leg of the relay's to ua-b with one packet captured
// at each time, in ms.
func arrivingAt(msecs ...int) rtp.Leg {
	l := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: relayB, Dst: bRTP, SSRC: 7}}
	for k, m := range msecs {
		l.Packets = append(l.Packets, rtp.Packet{At: msAt(m), Seq: uint16(k), Timestamp: 160 * uint32(k)})
	}
	return l
}

// verdicts returns the verdict of each packet.
func verdicts(vs []judge.PacketVerdict) []judge.Verdict {
	var out []judge.Verdict
	for _, v := range vs {
		out = append(out, v.Verdict)
	}
	return out
}

// TestArrivalThreeWay splits arrivals at E_min + D_dir, which is still
// clear, and E_max + D_dir, which is still uncertain.
func TestArrivalThreeWay(t *testing.T) {
	legs := []rtp.Leg{arrivingAt(7990, 8020, 8021, 8022, 8023, 9000)}
	got := judge.Arrival(legs, judge.Sight{Point: "bridge", Dst: bRTP}, inj, 20*time.Millisecond)
	want := []judge.Verdict{judge.Clear, judge.Clear, judge.Uncertain, judge.Uncertain, judge.Violation, judge.Violation}
	if !slices.Equal(verdicts(got), want) {
		t.Fatalf("verdicts %v, want %v", verdicts(got), want)
	}
	if got[4].At != msAt(8023) || got[4].Seq != 4 || got[4].SSRC != 7 || got[4].Timestamp != 640 {
		t.Errorf("violation %+v, want seq 4 of SSRC 7 at 8.023 s", got[4])
	}
	if s := judge.Count(got); s != (judge.Seen{Definite: 2, Uncertain: 2}) {
		t.Errorf("count %+v, want 2 definite and 2 uncertain", s)
	}
}

// TestArrivalOwnBound judges each direction by its own bound: the other
// direction is slower, and its tail packet at E_max + 40 ms is legal
// under its 60 ms bound though it would break A to B's 20 ms.
func TestArrivalOwnBound(t *testing.T) {
	dDir := map[string]time.Duration{
		judge.DirKey("ua-a", "relay-1", "ua-b"): 20 * time.Millisecond,
		judge.DirKey("ua-b", "relay-1", "ua-a"): 60 * time.Millisecond,
	}
	toA := arrivingAt(8042)
	toA.Key.Src, toA.Key.Dst = relayA, aRTP
	legs := []rtp.Leg{arrivingAt(8010), toA}
	ab := judge.Arrival(legs, judge.Sight{Point: "bridge", Dst: bRTP}, inj, dDir["ua-a/relay-1/ua-b"])
	ba := judge.Arrival(legs, judge.Sight{Point: "bridge", Dst: aRTP}, inj, dDir["ua-b/relay-1/ua-a"])
	if len(ab) != 1 || ab[0].Verdict != judge.Clear {
		t.Errorf("a to b: %+v, want one clear packet", ab)
	}
	if len(ba) != 1 || ba[0].Verdict != judge.Clear {
		t.Errorf("b to a: %+v, want one clear packet", ba)
	}
	if v := judge.Arrival(legs, judge.Sight{Point: "bridge", Dst: aRTP}, inj, dDir["ua-a/relay-1/ua-b"]); v[0].Verdict != judge.Violation {
		t.Errorf("b to a under a to b's bound: %v, want a violation", v[0].Verdict)
	}
}

// TestArrivalOtherPoint leaves out packets another capture point saw.
func TestArrivalOtherPoint(t *testing.T) {
	tap := arrivingAt(9000)
	tap.Key.CapturePoint = "tap-b"
	if got := judge.Arrival([]rtp.Leg{tap}, judge.Sight{Point: "bridge", Dst: bRTP}, inj, 20*time.Millisecond); got != nil {
		t.Errorf("verdicts %+v, want none", got)
	}
}
