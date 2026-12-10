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

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// callLegs are ua-a and ua-b through relay-1, RTCP on the next port.
var callLegs = judge.Legs{
	Caller:         judge.Endpoint{RTP: aRTP, RTCP: ap("10.77.10.21:4001")},
	Callee:         judge.Endpoint{RTP: bRTP, RTCP: ap("10.77.10.22:4001")},
	RelayForCaller: judge.Endpoint{RTP: relayA, RTCP: ap("10.77.10.11:20145")},
	RelayForCallee: judge.Endpoint{RTP: relayB, RTCP: ap("10.77.10.11:20171")},
}

func udp(ms int, src, dst string) capture.UDP {
	return capture.UDP{At: msAt(ms), Src: ap(src), Dst: ap(dst), Payload: []byte{0x80, 0}}
}

// clean is a call's media both ways, its SIP and a DNS query.
func clean() []capture.UDP {
	return []capture.UDP{
		udp(1000, "10.77.10.21:4000", "10.77.10.11:20144"),
		udp(1001, "10.77.10.11:20170", "10.77.10.22:4000"),
		udp(1002, "10.77.10.22:4000", "10.77.10.11:20170"),
		udp(1003, "10.77.10.11:20144", "10.77.10.21:4000"),
		udp(1004, "10.77.10.21:4001", "10.77.10.11:20145"),
		udp(1005, "10.77.10.21:5060", "10.77.10.10:5060"),
		udp(1006, "10.77.10.21:41000", "10.77.10.1:53"),
	}
}

// TestPacketsSameRelay leaves a second call on the same relay out.
func TestPacketsSameRelay(t *testing.T) {
	other := append(clean(), udp(1007, "10.77.10.23:4000", "10.77.10.11:20200"), udp(1008, "10.77.10.11:20230", "10.77.10.24:4000"))
	if j := judge.JudgePackets(dir, callLegs, other, "capture/bridge.pcap", false); j.Result != judge.Holds {
		t.Errorf("%s %q, want holds", j.Result, j.Reasons)
	}
}

// TestMarkersNotForeign leaves out the markers the injector sends to the
// relay's port 9; the relay's ICMP replies are not UDP datagrams.
func TestMarkersNotForeign(t *testing.T) {
	marked := append(clean(), udp(900, "10.77.10.30:40000", "10.77.10.11:9"), udp(21000, "10.77.10.30:40000", "10.77.10.11:9"))
	if j := judge.JudgePackets(dir, callLegs, marked, "capture/bridge.pcap", false); j.Result != judge.Holds {
		t.Errorf("%s %q, want holds", j.Result, j.Reasons)
	}
}

func TestPackets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []capture.UDP
		want  []string
	}{
		{"clean", nil, nil},
		{"direct to the callee", []capture.UDP{udp(2000, "10.77.10.21:4000", "10.77.10.22:4000")},
			[]string{"content/packets: 1 direct between the UAs, first 10.77.10.21:4000 to 10.77.10.22:4000 at 12:00:02.000"}},
		{"direct both ways", []capture.UDP{udp(2000, "10.77.10.21:4000", "10.77.10.22:4000"), udp(3000, "10.77.10.22:4000", "10.77.10.21:4000")},
			[]string{"content/packets: 2 direct between the UAs, first 10.77.10.21:4000 to 10.77.10.22:4000 at 12:00:02.000"}},
		{"a foreign source to the caller", []capture.UDP{udp(5000, "10.77.10.30:4000", "10.77.10.21:4000")},
			[]string{"content/packets: 1 from outside the call, first 10.77.10.30:4000 to 10.77.10.21:4000 at 12:00:05.000"}},
		{"the other call's relay port to the caller", []capture.UDP{udp(6000, "10.77.10.11:20230", "10.77.10.21:4000")},
			[]string{"content/packets: 1 from outside the call, first 10.77.10.11:20230 to 10.77.10.21:4000 at 12:00:06.000"}},
		{"the other call's UA to this call's relay port", []capture.UDP{udp(7000, "10.77.10.23:4000", "10.77.10.11:20170")},
			[]string{"content/packets: 1 from outside the call, first 10.77.10.23:4000 to 10.77.10.11:20170 at 12:00:07.000"}},
	} {
		j := judge.JudgePackets(dir, callLegs, append(clean(), tc.extra...), "capture/bridge.pcap", false)
		want := judge.Holds
		if tc.want != nil {
			want = judge.Fail
		}
		if j.Kind != judge.Packets || j.Result != want || !slices.Equal(j.Reasons, tc.want) {
			t.Errorf("%s: %s %s %q, want packets %s %q", tc.name, j.Kind, j.Result, j.Reasons, want, tc.want)
		}
		// A failure spans the datagrams that break the rule.
		if n := len(tc.extra); n > 0 && (!j.EvidenceFrom.Equal(tc.extra[0].At) || !j.EvidenceTo.Equal(tc.extra[n-1].At)) {
			t.Errorf("%s: evidence from %v to %v, want %v to %v", tc.name, j.EvidenceFrom, j.EvidenceTo, tc.extra[0].At, tc.extra[n-1].At)
		}
	}
}

// TestPacketsSharedAddress fails a datagram from one UA to the other when
// both have the same address.
func TestPacketsSharedAddress(t *testing.T) {
	l := callLegs
	l.Callee = judge.Endpoint{RTP: ap("10.77.10.21:4002"), RTCP: ap("10.77.10.21:4003")}
	j := judge.JudgePackets(dir, l, []capture.UDP{udp(2000, "10.77.10.21:4000", "10.77.10.21:4002")}, "capture/bridge.pcap", false)
	if j.Result != judge.Fail {
		t.Errorf("%s %q, want fail", j.Result, j.Reasons)
	}
}

// TestFragmentCountersRaised notes that the capture's fragments are only
// the analyzer's input; the judgment itself stands.
func TestFragmentCountersRaised(t *testing.T) {
	note := "the IP fragment counters rose during the capture: its fragments are the analyzer's input only, not evidence of what was sent"
	j := judge.JudgePackets(dir, callLegs, clean(), "capture/bridge.pcap", true)
	if j.Result != judge.Holds || !slices.Equal(j.Notes, []string{note}) {
		t.Errorf("%s notes %q, want holds with %q", j.Result, j.Notes, note)
	}
	if j := judge.JudgePackets(dir, callLegs, clean(), "capture/bridge.pcap", false); j.Notes != nil {
		t.Errorf("counters steady: notes %q, want none", j.Notes)
	}
}

// TestPacketsReassembled fails on datagrams reassembled from IP fragments
// as on any other, unless the fragment counters rose: then they void the
// judgment, and only a datagram sent whole fails it.
func TestPacketsReassembled(t *testing.T) {
	direct, foreign := udp(2000, "10.77.10.21:4000", "10.77.10.22:4000"), udp(5000, "10.77.10.30:4000", "10.77.10.21:4000")
	direct.Reassembled, foreign.Reassembled = true, true
	whole := udp(6000, "10.77.10.22:4000", "10.77.10.21:4000")
	for _, tc := range []struct {
		name   string
		raised bool
		extra  []capture.UDP
		want   judge.Result
		reason string
	}{
		{"counters steady", false, []capture.UDP{direct, foreign}, judge.Fail,
			"content/packets: 1 direct between the UAs, first 10.77.10.21:4000 to 10.77.10.22:4000 at 12:00:02.000"},
		{"counters rose", true, []capture.UDP{direct, foreign}, judge.Void,
			"observation-requirement/uncertain-packets: 2 reassembled from IP fragments while the counters rose, first 10.77.10.21:4000 to 10.77.10.22:4000 at 12:00:02.000"},
		{"counters rose, one sent whole", true, []capture.UDP{direct, whole}, judge.Fail,
			"content/packets: 1 direct between the UAs, first 10.77.10.22:4000 to 10.77.10.21:4000 at 12:00:06.000"},
	} {
		j := judge.JudgePackets(dir, callLegs, append(clean(), tc.extra...), "capture/bridge.pcap", tc.raised)
		if j.Result != tc.want || len(j.Reasons) == 0 || j.Reasons[0] != tc.reason {
			t.Errorf("%s: %s %q, want %s with %q first", tc.name, j.Result, j.Reasons, tc.want, tc.reason)
		}
	}
}

func TestBelongs(t *testing.T) {
	for _, tc := range []struct {
		u    capture.UDP
		want bool
	}{
		{udp(0, "10.77.10.21:4000", "10.77.10.11:20144"), true},
		{udp(0, "10.77.10.30:4000", "10.77.10.21:4000"), true},
		{udp(0, "10.77.10.21:41000", "10.77.10.1:53"), true},
		{udp(0, "10.77.10.23:4000", "10.77.10.11:20170"), true},
		{udp(0, "10.77.10.23:4000", "10.77.10.11:20200"), false},
		{udp(0, "10.77.10.30:40000", "10.77.10.11:9"), false},
	} {
		if got := callLegs.Belongs(tc.u); got != tc.want {
			t.Errorf("%v to %v: %v, want %v", tc.u.Src, tc.u.Dst, got, tc.want)
		}
	}
}
