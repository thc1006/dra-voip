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
	"bytes"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestForked judges a call whose capture has no SIP of ua-d: ua-d's branch
// was not canceled, and no NG of the call says whether its side was
// deleted. Media at ua-d's tap fails the third check, which is void when
// that tap is not whole or saw no SIP to and from ua-d.
func TestForked(t *testing.T) {
	sipB := netip.MustParseAddrPort("10.77.10.22:5060")
	call := []capture.UDP{
		{At: t0, Src: sipA, Dst: sipKam, Payload: sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "10.77.10.21:4000")},
		{At: t0.Add(time.Second), Src: sipKam, Dst: sipB, Payload: sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK", "10.77.10.21:4000")},
		{At: t0.Add(21 * time.Second), Src: sipA, Dst: sipKam, Payload: sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE", "10.77.10.21:4000")},
	}
	sipD := netip.MustParseAddrPort("10.77.10.24:5060")
	ringing := []capture.UDP{{Src: sipKam, Dst: sipD}, {Src: sipD, Dst: sipKam}}
	media := capture.UDP{Src: netip.MustParseAddrPort("10.77.10.11:20004"), Dst: netip.MustParseAddrPort("10.77.10.24:4000")}
	sight := sights{hosts: map[string]string{"ua-d": "tap-ua-2"}, first: "tap-cp"}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	ok := runjson.CaptureHealth{Capture: "tap-ua-2", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}
	notReady := ok
	notReady.Ready.OK = false
	for _, tc := range []struct {
		name   string
		tap    []capture.UDP
		health runjson.CaptureHealth
		want   string
	}{
		{"no media", ringing, ok, "fork holds "},
		{"media", append(ringing, media), ok, "fork fail content/fork: fork no media: 1 datagrams to or from ua-d off the SIP port"},
		{"tap not ready", ringing, notReady, "capture-completeness void observation-requirement/capture-ready: not ok in run.json"},
		{"no SIP at the tap", nil, ok, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
		{"no SIP from ua-d", ringing[:1], ok, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
		{"no SIP to ua-d", ringing[1:], ok, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
	} {
		r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{tc.health}}
		pts := []seen{{Point: Point{ID: "tap-cp"}, udps: call}, {Point: Point{ID: "tap-ua-2"}, udps: tc.tap}}
		var got []string
		for i, j := range forked(r, Input{Topology: topology.G0a(), Fork: "ua-d"}, c, pts, sight) {
			want, from, to := []string{"tap-cp", "tap-ua-2"}, r.Start, r.End
			if i < 2 {
				key := ""
				if len(j.Reasons) > 0 {
					key = string(judge.KeyOf(j.Reasons[0]))
				}
				got = append(got, string(j.Kind)+" "+string(j.Result)+" "+key)
			} else {
				got = append(got, string(j.Kind)+" "+string(j.Result)+" "+strings.Join(j.Reasons, "; "))
				want, from, to = []string{"tap-ua-2"}, t0.Add(time.Second), t0.Add(21*time.Second)
			}
			if !slices.Equal(j.Evidence, want) || !j.EvidenceFrom.Equal(from) || !j.EvidenceTo.Equal(to) {
				t.Errorf("%s: judgment %d %+v, want evidence %q from %v to %v", tc.name, i, j, want, from, to)
			}
		}
		if want := []string{"fork fail content/fork", "fork void observation-requirement/input", tc.want}; !slices.Equal(got, want) {
			t.Errorf("%s: results %q, want %q", tc.name, got, want)
		}
	}
}

// TestForkedNoInvite judges a call whose capture at tap-cp lacks the
// caller's INVITE: ForkBranch has no call to check, so all three checks
// are void, with or without Kamailio's pick. Media at ua-d still fails the
// third, over the run's time, as tap-cp has none of the call's.
func TestForkedNoInvite(t *testing.T) {
	sipD := netip.MustParseAddrPort("10.77.10.24:5060")
	ok := runjson.CaptureHealth{Capture: "tap-ua-2", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}
	r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{ok}}
	pts := []seen{{Point: Point{ID: "tap-cp"}}, {Point: Point{ID: "tap-ua-2"}, udps: []capture.UDP{{Src: sipKam, Dst: sipD}, {Src: sipD, Dst: sipKam}}}}
	sight := sights{hosts: map[string]string{"ua-d": "tap-ua-2"}, first: "tap-cp"}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	var want []judge.Judgment
	for _, name := range []string{"fork sip canceled", "fork ng deleted", "fork no media"} {
		want = append(want, judge.Judgment{Kind: judge.Fork, Result: judge.Void, Evidence: []string{"tap-cp", "tap-ua-2"}, EvidenceFrom: r.Start, EvidenceTo: r.End,
			Reasons: []string{judge.ObservationInput.Reason(name + ": no call to check: no INVITE from 10.77.10.21:5060 to 10.77.10.5:5060")}})
	}
	in := Input{Topology: topology.G0a(), Fork: "ua-d"}
	for _, in.NoPick = range [][]string{nil, {"ua-a"}} {
		if got := forked(r, in, c, pts, sight); !reflect.DeepEqual(got, want) {
			t.Errorf("no pick %q: judgments %+v, want %+v", in.NoPick, got, want)
		}
	}
	pts[1].udps = append(pts[1].udps, capture.UDP{Src: netip.MustParseAddrPort("10.77.10.11:20004"), Dst: netip.MustParseAddrPort("10.77.10.24:4000")})
	want[2] = judge.Judgment{Kind: judge.Fork, Result: judge.Fail, Evidence: []string{"tap-ua-2"}, EvidenceFrom: r.Start, EvidenceTo: r.End, Parse: make([]judge.Parse, 1),
		Reasons: []string{judge.Content(judge.Fork).Reason("fork no media: 1 datagrams to or from ua-d off the SIP port")}}
	if got := forked(r, in, c, pts, sight); !reflect.DeepEqual(got, want) {
		t.Errorf("with media at ua-d: judgments %+v, want %+v", got, want)
	}
}

// TestForkedNoPick judges a call that relay-1, of the caller's set, refused
// and relay-2 took. Without Kamailio's pick the check of the branch's delete
// fails when it holds on no relay that took an offer, and is void otherwise;
// the checks of ua-d's SIP and media need no pick.
func TestForkedNoPick(t *testing.T) {
	sipB, sipD := netip.MustParseAddrPort("10.77.10.22:5060"), netip.MustParseAddrPort("10.77.10.24:5060")
	invite, connect, bye := t0, t0.Add(time.Second), t0.Add(21*time.Second)
	sip := func(at time.Time, src, dst netip.AddrPort, start, cseq string) capture.UDP {
		return capture.UDP{At: at, Src: src, Dst: dst, Payload: sipMsg(start, cseq, "10.77.10.21:4000")}
	}
	call := []capture.UDP{
		sip(invite, sipA, sipKam, "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE"),
		sip(invite, sipKam, sipD, "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE"),
		sip(invite, sipD, sipKam, "SIP/2.0 180 Ringing", "1 INVITE"),
		sip(connect, sipKam, sipD, "CANCEL sip:ua-b@10.77.10.22 SIP/2.0", "1 CANCEL"),
		sip(connect, sipD, sipKam, "SIP/2.0 487 Request Terminated", "1 INVITE"),
		sip(connect, sipKam, sipB, "ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK"),
		sip(bye, sipA, sipKam, "BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE"),
	}
	top := topology.G0a()
	ng := func(relay int, cmd, via, result string) []capture.UDP {
		kam, r := netip.AddrPortFrom(top.Kamailio.IP, 30000), netip.AddrPortFrom(top.Relays[relay].IP, top.Relays[relay].NGPort)
		cookie := fmt.Sprintf("%d%s%s ", relay, cmd, via)
		return []capture.UDP{{Src: kam, Dst: r, Payload: fmt.Appendf(nil, "%sd7:call-id2:c17:command%d:%s10:via-branch%d:%se", cookie, len(cmd), cmd, len(via), via)},
			{Src: r, Dst: kam, Payload: fmt.Appendf(nil, "%sd6:result%d:%se", cookie, len(result), result)}}
	}
	refused := slices.Concat(call, ng(0, "offer", "z9b", "error"), ng(1, "offer", "z9b", "ok"), ng(1, "offer", "z9d", "ok"), ng(1, "answer", "z9b", "ok"))
	deleted := slices.Concat(refused, ng(1, "delete", "z9d", "ok"))
	noReply := slices.DeleteFunc(slices.Clone(refused), func(u capture.UDP) bool { return u.Src.Port() == top.Relays[1].NGPort })
	late := slices.Concat(deleted, ng(0, "offer", "z9b", "ok"))
	noCancel := slices.DeleteFunc(slices.Clone(deleted), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("CANCEL")) })
	ringing := call[1:3]
	media := append(slices.Clone(ringing), capture.UDP{At: connect, Src: netip.MustParseAddrPort("10.77.10.11:20004"), Dst: netip.MustParseAddrPort("10.77.10.24:4000")})
	noDelete := "fail content/fork: fork ng deleted: no delete of via-branch z9d that relay-2 replied ok to"
	noMedia := "fail content/fork: fork no media: 1 datagrams to or from ua-d off the SIP port"
	for _, tc := range []struct {
		name     string
		set      int
		noPick   []string
		udps     []capture.UDP
		tap      []capture.UDP
		sip, ngs string
		media    string
	}{
		{"pick known", 2, []string{"ua-c"}, deleted, ringing, "holds ", "holds ", "holds "},
		{"no pick, on relay-1's set", 1, []string{"ua-a"}, deleted, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, on relay-2's set", 2, []string{"ua-a"}, deleted, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, no relay deleted it", 1, []string{"ua-a"}, refused, ringing, "holds ", noDelete, "holds "},
		{"no pick, a late ok of relay-1", 1, []string{"ua-a"}, late, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, no reply of a relay", 1, []string{"ua-a"}, noReply, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, no NG", 1, []string{"ua-a"}, call, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, not canceled", 1, []string{"ua-a"}, noCancel, ringing, "fail content/fork: fork sip canceled: no CANCEL between 10.77.10.5:5060 and 10.77.10.24:5060", "void " + noPick, "holds "},
		{"no pick, media", 1, []string{"ua-a"}, deleted, media, "holds ", "void " + noPick, noMedia},
	} {
		top.Sets = map[string]int{"ua-a": tc.set}
		r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{{Capture: "tap-ua-2",
			Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}}}
		pts := []seen{{Point: Point{ID: "tap-cp"}, udps: tc.udps}, {Point: Point{ID: "tap-ua-2"}, udps: tc.tap}}
		var got []string
		for _, j := range forked(r, Input{Topology: top, NoPick: tc.noPick, Fork: "ua-d"}, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, pts,
			sights{hosts: map[string]string{"ua-d": "tap-ua-2"}, first: "tap-cp"}) {
			got = append(got, string(j.Result)+" "+strings.Join(j.Reasons, "; "))
		}
		if want := []string{tc.sip, tc.ngs, tc.media}; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", tc.name, got, want)
		}
	}
}

// TestAnalyzeFork adds the fork judgments to a run whose input names the
// UA that only rang, and none to one that names none. The run's call is
// ua-a's to ua-b; tap-cp, which sees ua-d here, has no health in run.json
// and no SIP of ua-d.
func TestAnalyzeFork(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ring string
		want []string
	}{
		{"", nil},
		{"ua-d", []string{
			"fork fail content/fork: fork sip canceled: no INVITE between 10.77.0.10:5060 and 10.77.0.24:5060",
			"fork void observation-requirement/input: fork ng deleted: no NG command of the call in the capture",
			"capture-completeness void observation-requirement/capture-ready: run.json has no health of tap-cp; observation-requirement/capture-ready: no SIP to and from ua-d",
		}},
	} {
		run, pcaps, udps := portBlockG0b(t)
		in := g0bRunDir(t, run, pcaps, udps)
		in.Oracle, in.Fork = p, tc.ring
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, j := range res.Analysis.Judgments {
			if j.Kind == judge.Fork || slices.ContainsFunc(j.Reasons, func(r string) bool { return strings.Contains(r, "no SIP to and from") }) {
				got = append(got, string(j.Kind)+" "+string(j.Result)+" "+strings.Join(j.Reasons, "; "))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("fork %q: judgments %q, want %q", tc.ring, got, tc.want)
		}
	}
}
