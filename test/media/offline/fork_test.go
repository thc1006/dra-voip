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
// was not canceled, and with no NG of the call in a whole capture its side
// was not deleted. Media at ua-d's tap fails the third check, which is void when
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
	cp := ok
	cp.Capture = "tap-cp"
	notReady := ok
	notReady.Ready.OK = false
	for _, tc := range []struct {
		name   string
		tap    []capture.UDP
		health runjson.CaptureHealth
		cut    int // frames of the tap cut short
		want   string
	}{
		{"no media", ringing, ok, 0, "fork holds "},
		{"media", append(ringing, media), ok, 0, "fork fail content/fork: fork no media: 1 datagrams to or from ua-d off the SIP port"},
		{"tap not ready", ringing, notReady, 0, "capture-completeness void observation-requirement/capture-ready: not ok in run.json"},
		{"frame cut short", ringing, ok, 1, "capture-completeness void observation-requirement/capture-drops: tap-ua-2 has 1 frames cut short"},
		{"no SIP at the tap", nil, ok, 0, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
		{"no SIP from ua-d", ringing[:1], ok, 0, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
		{"no SIP to ua-d", ringing[1:], ok, 0, "capture-completeness void observation-requirement/capture-ready: no SIP to and from ua-d"},
	} {
		r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{cp, tc.health}}
		pts := []seen{{Point: Point{ID: "tap-cp"}, udps: call}, {Point: Point{ID: "tap-ua-2"}, udps: tc.tap, st: capture.Stats{Truncated: tc.cut}}}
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
		if want := []string{"fork fail content/fork", "fork fail content/fork", tc.want}; !slices.Equal(got, want) {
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
	cp := ok
	cp.Capture = "tap-cp"
	r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{cp, ok}}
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

// TestForkedCaptureNotWhole judges faults of the fork's SIP and NG with
// tap-cp whole, with drops there, and with fragments of its file not put
// together. One that a lost message explains is void unless tap-cp is
// whole; one that tap-cp saw always fails. The loss adds a void of its own.
func TestForkedCaptureNotWhole(t *testing.T) {
	sipD := netip.MustParseAddrPort("10.77.10.24:5060")
	relay := topology.G0a().Relays[0]
	ngKam, ngRelay := netip.MustParseAddrPort("10.77.10.5:34567"), netip.AddrPortFrom(relay.IP, relay.NGPort)
	invite := "INVITE sip:ua-b@10.77.10.22 SIP/2.0"
	msg := func(src, dst netip.AddrPort, start, cseq string) capture.UDP {
		return capture.UDP{At: t0, Src: src, Dst: dst, Payload: sipMsg(start, cseq, "10.77.10.21:4000")}
	}
	cancel, ringing487 := msg(sipKam, sipD, "CANCEL sip:ua-b@10.77.10.22 SIP/2.0", "1 CANCEL"), msg(sipD, sipKam, "SIP/2.0 487 Request Terminated", "1 INVITE")
	sip := func(end ...capture.UDP) []capture.UDP {
		return append([]capture.UDP{msg(sipA, sipKam, invite, "1 INVITE"), msg(sipKam, sipD, invite, "1 INVITE"), msg(sipD, sipKam, "SIP/2.0 180 Ringing", "1 INVITE")}, end...)
	}
	// ng is an NG command naming via-branch via and the relay's reply to it.
	ng := func(cookie, cmd, via, result string) []capture.UDP {
		return []capture.UDP{
			{At: t0, Src: ngKam, Dst: ngRelay, Payload: fmt.Appendf(nil, "%s d7:call-id2:c17:command%d:%s10:via-branch%d:%se", cookie, len(cmd), cmd, len(via), via)},
			{At: t0, Src: ngRelay, Dst: ngKam, Payload: fmt.Appendf(nil, "%s d6:result%d:%se", cookie, len(result), result)},
		}
	}
	offerB, offerD, answer := ng("o1", "offer", "z9b", "ok"), ng("o2", "offer", "z9d", "ok"), ng("a1", "answer", "z9b", "ok")
	whole := runjson.CaptureHealth{Capture: "tap-cp", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}
	drops := whole
	drops.Drops.OK = false
	sight := sights{hosts: map[string]string{"ua-d": "tap-ua-2"}, first: "tap-cp"}
	const holds, fail, void = "holds", "fail content/fork", "void observation-requirement/input"
	const kernel = "observation-requirement/capture-drops: not ok in run.json"
	const file = "observation-requirement/capture-drops: tap-cp has 2 fragments not put together"
	good := slices.Concat(sip(cancel, ringing487), offerB, offerD, answer, ng("b1", "delete", "z9d", "ok"))
	for _, tc := range []struct {
		name    string
		cp      []capture.UDP
		sip, ng [2]string // with tap-cp whole, with a loss
	}{
		{"no fault", good, [2]string{holds, holds}, [2]string{holds, holds}},
		{"no CANCEL", slices.Concat(sip(ringing487), good[5:]), [2]string{fail, void}, [2]string{holds, holds}},
		{"ua-d answered", slices.Concat(sip(cancel, msg(sipD, sipKam, "SIP/2.0 200 OK", "1 INVITE")), good[5:]), [2]string{fail, fail}, [2]string{holds, holds}},
		{"ua-d busy", slices.Concat(sip(cancel, msg(sipD, sipKam, "SIP/2.0 486 Busy Here", "1 INVITE")), good[5:]), [2]string{fail, fail}, [2]string{holds, holds}},
		{"SIP not parsed", append(slices.Clone(good), capture.UDP{At: t0, Src: sipKam, Dst: sipD, Payload: []byte("not SIP")}), [2]string{fail, fail}, [2]string{holds, holds}},
		{"no NG", good[:5], [2]string{holds, holds}, [2]string{fail, void}},
		{"no answer", slices.Concat(good[:5], offerB, offerD, ng("b1", "delete", "z9d", "ok")), [2]string{holds, holds}, [2]string{fail, void}},
		{"no branch delete", slices.Concat(good[:5], offerB, offerD, answer), [2]string{holds, holds}, [2]string{fail, void}},
		{"branch delete refused", slices.Concat(good[:5], offerB, offerD, answer, ng("b1", "delete", "z9d", "error")), [2]string{holds, holds}, [2]string{fail, void}},
		{"answered branch deleted", slices.Concat(good[:5], offerB, offerD, answer, ng("b1", "delete", "z9b", "ok")), [2]string{holds, holds}, [2]string{fail, fail}},
		{"answered branch deleted, one offer", slices.Concat(good[:5], offerB, answer, ng("b1", "delete", "z9b", "ok")), [2]string{holds, holds}, [2]string{fail, fail}},
		{"two offers with one via-branch", slices.Concat(good[:5], offerB, ng("o2", "offer", "z9b", "ok"), answer), [2]string{holds, holds}, [2]string{fail, void}},
		{"third offer", slices.Concat(good, ng("o3", "offer", "z9x", "ok")), [2]string{holds, holds}, [2]string{fail, fail}},
	} {
		for _, tap := range []struct {
			name   string
			health runjson.CaptureHealth
			st     capture.Stats
			why    []string // reasons of the added void
		}{
			{"whole", whole, capture.Stats{}, nil},
			{"drops", drops, capture.Stats{}, []string{kernel}},
			{"fragments lost", whole, capture.Stats{FragmentsDropped: 2}, []string{file}},
			{"drops and fragments lost", drops, capture.Stats{FragmentsDropped: 2}, []string{kernel, file}},
		} {
			r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{tap.health}}
			pts := []seen{{Point: Point{ID: "tap-cp"}, udps: tc.cp, st: tap.st}, {Point: Point{ID: "tap-ua-2"}}}
			js := forked(r, Input{Topology: topology.G0a(), Fork: "ua-d"}, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, pts, sight)
			var got []string
			for _, j := range js {
				if slices.Contains(j.Evidence, "tap-cp") {
					key := ""
					if len(j.Reasons) > 0 {
						key = " " + string(judge.KeyOf(j.Reasons[0]))
					}
					got = append(got, string(j.Result)+key)
				}
			}
			i := min(len(tap.why), 1)
			want := []string{tc.sip[i], tc.ng[i]}
			if i == 1 {
				want = append(want, "void observation-requirement/capture-drops")
				if j := js[len(js)-1]; !slices.Equal(j.Reasons, tap.why) || !slices.Equal(j.Evidence, []string{"tap-cp"}) || !j.EvidenceFrom.Equal(r.Start) || !j.EvidenceTo.Equal(r.End) {
					t.Errorf("%s, tap-cp %s: the added void is %+v, want reasons %q and tap-cp for the whole run", tc.name, tap.name, j, tap.why)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, tap-cp %s: %q, want %q", tc.name, tap.name, got, want)
			}
		}
	}
}

// TestForkedNoPick judges a call that relay-1, of the caller's set, refused
// and relay-2 took. Without Kamailio's pick the check of the branch's delete
// is made with each relay as the pick: it fails if it fails with every one,
// and is void otherwise. The checks of ua-d's SIP and media need no pick.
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
	late := slices.Concat(deleted, ng(0, "offer", "z9b", "ok"))
	noCancel := slices.DeleteFunc(slices.Clone(deleted), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("CANCEL")) })
	ringing := call[1:3]
	media := append(slices.Clone(ringing), capture.UDP{At: connect, Src: netip.MustParseAddrPort("10.77.10.11:20004"), Dst: netip.MustParseAddrPort("10.77.10.24:4000")})
	noCanceled := "fail content/fork: fork sip canceled: not in the capture: no CANCEL between 10.77.10.5:5060 and 10.77.10.24:5060"
	noNG := "fail content/fork: fork ng deleted: relay-1: not in the capture: no NG command of the call; relay-2: not in the capture: no NG command of the call"
	noMedia := "fail content/fork: fork no media: 1 datagrams to or from ua-d off the SIP port"
	// run returns forked's judgments, with drops at tap-cp or a whole capture.
	run := func(set int, noPick []string, udps, tap []capture.UDP, drops bool) []string {
		top.Sets = map[string]int{"ua-a": set}
		ok := runjson.CaptureHealth{Capture: "tap-ua-2", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}
		cp := ok
		cp.Capture, cp.Drops.OK = "tap-cp", !drops
		r := runjson.Run{Start: t0, End: t0.Add(time.Minute), CaptureHealth: []runjson.CaptureHealth{cp, ok}}
		pts := []seen{{Point: Point{ID: "tap-cp"}, udps: udps}, {Point: Point{ID: "tap-ua-2"}, udps: tap}}
		var got []string
		for _, j := range forked(r, Input{Topology: top, NoPick: noPick, Fork: "ua-d"}, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, pts,
			sights{hosts: map[string]string{"ua-d": "tap-ua-2"}, first: "tap-cp"}) {
			got = append(got, string(j.Result)+" "+strings.Join(j.Reasons, "; "))
		}
		return got
	}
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
		{"no pick, a late ok of relay-1", 1, []string{"ua-a"}, late, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, no set", 0, []string{"ua-a"}, deleted, ringing, "holds ", "void " + noPick, "holds "},
		{"no pick, no set, not canceled, media, no NG", 0, []string{"ua-a"}, slices.Concat(call[:3], call[4:]), media, noCanceled, noNG, noMedia},
		{"no pick, not canceled", 1, []string{"ua-a"}, noCancel, ringing, noCanceled, "void " + noPick, "holds "},
		{"no pick, media", 1, []string{"ua-a"}, deleted, media, "holds ", "void " + noPick, noMedia},
	} {
		got := run(tc.set, tc.noPick, tc.udps, tc.tap, false)
		if want := []string{tc.sip, tc.ngs, tc.media}; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", tc.name, got, want)
		}
	}
	took := func(relay int, more ...capture.UDP) []capture.UDP {
		return slices.Concat(ng(relay, "offer", "z9b", "ok"), ng(relay, "offer", "z9d", "ok"), ng(relay, "answer", "z9b", "ok"), more)
	}
	right := func(relay int) []capture.UDP { return ng(relay, "delete", "z9d", "ok") }
	wrong := func(relay int) []capture.UDP { return ng(relay, "delete", "z9b", "ok") }
	noReply := slices.DeleteFunc(took(1, right(1)...), func(u capture.UDP) bool { return u.Dst.Addr() == top.Kamailio.IP })
	const fail, missing = "fail content/fork: fork ng deleted: ", "void observation-requirement/input: fork ng deleted: "
	relays := top.Relays
	for _, tc := range []struct {
		name   string
		relays int
		ng     []capture.UDP
		want   [2]string // with tap-cp whole, with drops
	}{
		{"no NG command", 2, nil, [2]string{fail, missing}},
		{"no reply of a relay", 2, noReply, [2]string{fail, missing}},
		{"both refused", 2, slices.Concat(ng(0, "offer", "z9b", "error"), ng(1, "offer", "z9b", "error")), [2]string{fail, missing}},
		{"relay-2 deleted the answered branch", 2, took(1, wrong(1)...), [2]string{fail, missing}},
		{"relay-2 got a third offer", 2, took(1, slices.Concat(ng(1, "offer", "z9x", "ok"), right(1))...), [2]string{fail, missing}},
		{"relay-2 deleted no branch", 2, took(1), [2]string{fail, missing}},
		{"relay-1 deleted none, relay-2 the answered one", 2, slices.Concat(took(0), took(1, wrong(1)...)), [2]string{fail, missing}},
		{"relay-1 deleted the answered one, relay-2 none", 2, slices.Concat(took(0, wrong(0)...), took(1)), [2]string{fail, missing}},
		{"relay-1 deleted the right one, relay-2 the answered one", 2, slices.Concat(took(0, right(0)...), took(1, wrong(1)...)), [2]string{"void " + noPick, "void " + noPick}},
		{"both deleted the answered branch", 2, slices.Concat(took(0, wrong(0)...), took(1, wrong(1)...)), [2]string{fail, fail}},
		{"the only relay deleted the answered branch", 1, took(0, wrong(0)...), [2]string{fail, fail}},
	} {
		top.Relays = relays[:tc.relays]
		for i, drops := range []bool{false, true} {
			if got := run(1, []string{"ua-a"}, slices.Concat(call, tc.ng), ringing, drops); !strings.HasPrefix(got[1], tc.want[i]) {
				t.Errorf("no pick, %s, drops %t: %q, want %q", tc.name, drops, got[1], tc.want[i])
			}
		}
	}
	top.Relays = nil
	if got := run(1, []string{"ua-a"}, call, ringing, false); !strings.HasPrefix(got[1], missing+"no call to check") {
		t.Errorf("no pick, no relay: %q, want no call to check", got[1])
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
			"fork void observation-requirement/input: fork sip canceled: not in the capture: no INVITE between 10.77.0.10:5060 and 10.77.0.24:5060",
			"fork void observation-requirement/input: fork ng deleted: not in the capture: no NG command of the call",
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
