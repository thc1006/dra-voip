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

package offline

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	t0     = time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	sipA   = netip.MustParseAddrPort("10.77.10.21:5060")
	sipB   = netip.MustParseAddrPort("10.77.10.22:5060")
	sipKam = netip.MustParseAddrPort("10.77.10.5:5060")
)

func sipMsg(start, cseq, rtp string) []byte {
	a := netip.MustParseAddrPort(rtp)
	body := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", a.Addr(), a.Addr(), a.Port())
	return fmt.Appendf(nil, "%s\r\nVia: SIP/2.0/UDP 10.77.10.21:5060;branch=z9hG4bK1\r\nFrom: <sip:ua-a@10.77.10.21>;tag=a\r\n"+
		"To: <sip:ua-b@10.77.10.22>\r\nCall-ID: c1\r\nCSeq: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
		start, cseq, len(body), body)
}

// directCall is ua-a calling ua-b with no relay in the SDPs, as in
// self-test 1, with one RTP packet from ua-a straight to ua-b and a
// datagram on the SIP port that is not SIP.
func directCall() []capture.UDP {
	inv := "INVITE sip:ua-b@10.77.10.22 SIP/2.0"
	msgs := []struct {
		src, dst netip.AddrPort
		msg      []byte
	}{
		{sipA, sipKam, sipMsg(inv, "1 INVITE", "10.77.10.21:4000")},
		{sipKam, sipB, sipMsg(inv, "1 INVITE", "10.77.10.21:4000")},
		{sipB, sipKam, sipMsg("SIP/2.0 200 OK", "1 INVITE", "10.77.10.22:4000")},
		{sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 INVITE", "10.77.10.22:4000")},
		{sipA, sipKam, []byte("not SIP")},
	}
	var out []capture.UDP
	for i, m := range msgs {
		out = append(out, capture.UDP{At: t0.Add(time.Duration(i) * time.Second), Src: m.src, Dst: m.dst, Payload: m.msg})
	}
	rtp := append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, 7}, make([]byte, 160)...)
	return append(out, capture.UDP{At: t0.Add(5 * time.Second), Src: netip.MustParseAddrPort("10.77.10.21:4000"),
		Dst: netip.MustParseAddrPort("10.77.10.22:4000"), Payload: rtp})
}

func TestNetworkDirectCall(t *testing.T) {
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	a, _ := network(topology.G0a(), []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: directCall()}})
	number(a.Judgments)
	var got []string
	for _, j := range a.Judgments {
		got = append(got, fmt.Sprintf("%s %s %s>%s %s", j.ID, j.Kind, j.Direction.From, j.Direction.To, j.Result))
	}
	want := []string{"sdp-1 sdp ua-a>ua-b fail", "sdp-2 sdp ua-b>ua-a fail", "packets-1 packets ua-a>ua-b fail", "rtcp-5 rtcp ua-a>ua-b holds"}
	// JudgeSDP also voids RTCP for each leg without a=rtcp.
	got = slices.DeleteFunc(got, func(s string) bool { return s[len(s)-4:] == "void" })
	if !slices.Equal(got, want) {
		t.Errorf("judgments %q, want %q", got, want)
	}
	if len(a.SDPs) != 4 || a.SDPs[2].Role != "relay-answer" || a.SDPs[2].Port != 4000 || !a.SDPs[2].At.Equal(t0.Add(3*time.Second)) {
		t.Errorf("SDPs %+v, want four, the relay's answer at 4000 at %v", a.SDPs, t0.Add(3*time.Second))
	}
	if want := []judge.Parse{{Path: "capture/bridge.pcap", UnparsedSIP: 1}}; !slices.Equal(a.Parse, want) {
		t.Errorf("parse %+v, want %+v", a.Parse, want)
	}
	// The SDPs are judged on the first point, here cp's tap.
	a, _ = network(topology.G0a(), []judge.Direction{d}, 20*time.Second, []seen{{Point: Point{ID: "tap-lm-cp"}, udps: directCall()}})
	if j := a.Judgments[0]; j.Kind != judge.SDP || !slices.Equal(j.Evidence, []string{"tap-lm-cp"}) {
		t.Errorf("first judgment %s on %q, want sdp on tap-lm-cp", j.Kind, j.Evidence)
	}
}

// TestNetworkNoSIP judges a call whose SIP the capture lacks: what rests
// on its SDPs is not measured, so it neither fails nor holds.
func TestNetworkNoSIP(t *testing.T) {
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	udps := directCall()
	a, _ := network(topology.G0a(), []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: udps[len(udps)-1:]}})
	var got []string
	for _, j := range a.Judgments {
		got = append(got, fmt.Sprintf("%s %s>%s %s %s", j.Kind, j.Direction.From, j.Direction.To, j.Result, j.Reasons))
	}
	why := "[observation-requirement/input: the capture has no message with the offer]"
	want := []string{"sdp ua-a>ua-b void " + why, "sdp ua-b>ua-a void " + why, "packets ua-a>ua-b void " + why, "rtcp ua-a>ua-b void " + why}
	if !slices.Equal(got, want) {
		t.Errorf("judgments %q, want %q", got, want)
	}
}

func TestCalls(t *testing.T) {
	ds := []runjson.Direction{
		{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c1", From: "ua-b", To: "ua-a"},
		{CallID: "c2", From: "ua-c", To: "ua-d"}, {CallID: "c2", From: "ua-d", To: "ua-c"},
	}
	want := []judge.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c2", From: "ua-c", To: "ua-d"}}
	if got := calls(ds); !slices.Equal(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

func TestRecordingClock(t *testing.T) {
	eps := 3.5
	r := runjson.Run{Environment: "g0b", UAs: []runjson.UA{{Name: "ua-b", Host: "ua-2"}},
		Clocks: &runjson.Clocks{LimitMs: 20, Probes: []runjson.Probes{{VM: "ua-1"}, {VM: "ua-2", File: "probe-ua-2", MaxEpsilonMs: &eps, Feasible: true}}}}
	if c, f, why := recordingClock(r, "ua-b"); why != nil || f != "probe-ua-2" || c != (judge.Clocks{VM: true, EpsilonRel: 3_500_000}) {
		t.Errorf("g0b ua-b: %+v, %q, %q, want ua-2's 3.5 ms in probe-ua-2", c, f, why)
	}
	if c, _, why := recordingClock(r, "ua-a"); why == nil {
		t.Errorf("g0b ua-a, not in uas: %+v, want it void", c)
	}
	// The probes' own record voids the bound, as run.json's rule does.
	keys := func() []judge.Key {
		_, _, why := recordingClock(r, "ua-b")
		var out []judge.Key
		for _, w := range why {
			out = append(out, judge.KeyOf(w))
		}
		return out
	}
	r.Clocks.Probes[1].Feasible = false
	if got, want := keys(), []judge.Key{"environment-assumption/clock-infeasible"}; !slices.Equal(got, want) {
		t.Errorf("g0b ua-b infeasible: %q, want %q", got, want)
	}
	r.Clocks.Probes[1].Feasible, eps = true, 25
	if got, want := keys(), []judge.Key{"declared-limit/epsilon-rel"}; !slices.Equal(got, want) {
		t.Errorf("g0b ua-b at 25 ms: %q, want %q", got, want)
	}
	r.Clocks.Probes[1].MaxEpsilonMs = nil
	if c, _, why := recordingClock(r, "ua-b"); why == nil {
		t.Errorf("g0b ua-b without epsilon: %+v, want it void", c)
	}
	r.Environment = "g0a-podman"
	if c, f, why := recordingClock(r, "ua-b"); why != nil || f != "" || c != (judge.Clocks{}) {
		t.Errorf("g0a: %+v, %q, %q, want the host's clock", c, f, why)
	}
}
