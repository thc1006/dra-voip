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

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// fourLegs is one RTCP compound on each leg of the call.
func fourLegs() []capture.UDP {
	return []capture.UDP{
		datagram(1000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, false)),
		datagram(1001, "10.77.10.11:20171", "10.77.10.22:4001", senderReport(7, false)),
		datagram(1002, "10.77.10.22:4001", "10.77.10.11:20171", senderReport(9, false)),
		datagram(1003, "10.77.10.11:20145", "10.77.10.21:4001", senderReport(9, false)),
	}
}

func rtcpPoint(f evidence.CaptureFacts, udps []capture.UDP) judge.RTCPPoint {
	return judge.RTCPPoint{Point: judge.Point{ID: "bridge", Health: evidence.Assess(f), Need: callSpan}, RTCP: udps}
}

// TestRTCPEveryLeg wants RTCP on every leg of M01 at a whole capture
// point, and voids a capture point that is not whole.
func TestRTCPEveryLeg(t *testing.T) {
	drop := facts(true)
	one := 1
	drop.KernelDrops = &one
	for _, tc := range []struct {
		name   string
		f      evidence.CaptureFacts
		udps   []capture.UDP
		result []judge.Result
		kinds  []judge.Kind
	}{
		{"four legs", facts(true), fourLegs(), []judge.Result{judge.Holds}, []judge.Kind{judge.RTCP}},
		{"no RTCP from the relay to ua-b", facts(true), slices.Delete(fourLegs(), 1, 2), []judge.Result{judge.Fail}, []judge.Kind{judge.RTCP}},
		{"a kernel drop", drop, slices.Delete(fourLegs(), 1, 2), []judge.Result{judge.Void, judge.Void}, []judge.Kind{judge.RTCP, judge.CaptureCompleteness}},
	} {
		js := judge.RTCPLegs(dir, callLegs, []judge.RTCPPoint{rtcpPoint(tc.f, tc.udps)})
		var res []judge.Result
		var kinds []judge.Kind
		for _, j := range js {
			res, kinds = append(res, j.Result), append(kinds, j.Kind)
		}
		if !slices.Equal(res, tc.result) || !slices.Equal(kinds, tc.kinds) {
			t.Errorf("%s: %v %v, want %v %v", tc.name, kinds, res, tc.kinds, tc.result)
		}
	}
	js := judge.RTCPLegs(dir, callLegs, []judge.RTCPPoint{rtcpPoint(facts(true), slices.Delete(fourLegs(), 1, 2))})
	want := []string{"content/rtcp-missing: bridge: no RTCP from 10.77.10.11 to 10.77.10.22"}
	if !slices.Equal(js[0].Reasons, want) || !slices.Equal(js[0].Evidence, []string{"bridge"}) {
		t.Errorf("reasons %q evidence %q, want %q on bridge", js[0].Reasons, js[0].Evidence, want)
	}
	// run.json takes no failure without the time of its evidence.
	if j := js[0]; !j.EvidenceFrom.Equal(callSpan.From) || !j.EvidenceTo.Equal(callSpan.To) {
		t.Errorf("evidence from %v to %v, want the call, %v to %v", j.EvidenceFrom, j.EvidenceTo, callSpan.From, callSpan.To)
	}
}

// TestRTCPPerCapturePoint judges each capture point on its own: a wrong
// destination seen at one of two fails with that point as evidence.
func TestRTCPPerCapturePoint(t *testing.T) {
	wrong := datagram(2000, "10.77.10.11:20171", "10.77.10.22:4005", senderReport(7, false))
	good := judge.RTCPSeen(dir, callLegs, fourLegs(), nil, "tap-ua-b")
	bad := judge.RTCPSeen(dir, callLegs, append(fourLegs(), wrong), nil, "vm-ua-b")
	if good.Result != judge.Holds || bad.Result != judge.Fail || !slices.Equal(bad.Evidence, []string{"vm-ua-b"}) {
		t.Errorf("tap %s, vm %s on %q, want holds, then fail on vm-ua-b", good.Result, bad.Result, bad.Evidence)
	}
}

// TestRTCPRecord keeps each leg's CNAMEs and longest interval, which
// are recorded but not judged: no CNAME and 8 s apart still hold.
func TestRTCPRecord(t *testing.T) {
	bare := rtcpPacket(0, 201, be32(7))
	udps := append(fourLegs(), datagram(9000, "10.77.10.21:4001", "10.77.10.11:20145", bare))
	got := judge.RTCPRecord(udps)
	first := judge.RTCPLeg{Src: ap("10.77.10.21:4001"), Dst: ap("10.77.10.11:20145"), Count: 2,
		CNAMEs: []string{"0123456789abcdef"}, LongestInterval: 8 * time.Second}
	if len(got) != 4 || !slices.Equal(got[0].CNAMEs, first.CNAMEs) || got[0].Src != first.Src || got[0].Dst != first.Dst ||
		got[0].Count != 2 || got[0].LongestInterval != first.LongestInterval {
		t.Errorf("record %+v, want 4 legs, the first %+v", got, first)
	}
	if j := judge.RTCPSeen(dir, callLegs, udps, nil, "bridge"); j.Result != judge.Holds {
		t.Errorf("no CNAME, 8 s apart: %s %q, want holds", j.Result, j.Reasons)
	}
}

// TestRTCPRecordItems takes the longest of two intervals, and of an SDES
// with two chunks the CNAMEs only: the first chunk has a NAME item too
// and ends 3 bytes short of a word.
func TestRTCPRecordItems(t *testing.T) {
	first := append(be32(7), 2, 1, 'n', 1, 3, 'a', 'b', 'c', 0, 0, 0, 0)
	sdes := rtcpPacket(2, 202, append(first, append(be32(8), 1, 3, 'x', 'y', 'z', 0)...))
	compound := append(rtcpPacket(0, 201, be32(7)), sdes...)
	var udps []capture.UDP
	for _, ms := range []int{1000, 6000, 7000} {
		udps = append(udps, datagram(ms, "10.77.10.21:4001", "10.77.10.11:20145", compound))
	}
	got := judge.RTCPRecord(udps)
	if len(got) != 1 || got[0].LongestInterval != 5*time.Second || !slices.Equal(got[0].CNAMEs, []string{"abc", "xyz"}) {
		t.Errorf("record %+v, want one leg, 5s apart at most, CNAMEs abc and xyz", got)
	}
}

// TestRTCPFailNextToVoid keeps a missing leg's fail at a whole point
// when another point is not whole.
func TestRTCPFailNextToVoid(t *testing.T) {
	drop := facts(true)
	one := 1
	drop.KernelDrops = &one
	tap := rtcpPoint(drop, fourLegs())
	tap.Point.ID = "tap-ua-b"
	js := judge.RTCPLegs(dir, callLegs, []judge.RTCPPoint{rtcpPoint(facts(true), slices.Delete(fourLegs(), 1, 2)), tap})
	got := audioSummary(js)
	want := []string{"rtcp fail content/rtcp-missing", "capture-completeness void observation-requirement/capture-drops"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestRTCPLegsNoPoint voids the check when no capture point is given,
// as NotSeen does: nothing seen is no evidence that every leg had RTCP.
func TestRTCPLegsNoPoint(t *testing.T) {
	got := audioSummary(judge.RTCPLegs(dir, callLegs, nil))
	if want := []string{"capture-completeness void observation-requirement/capture-ready"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
