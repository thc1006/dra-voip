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

package g0a

import (
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestCaptureHealthFromRun(t *testing.T) {
	r, dir := smokeRun(t)
	// sipSteps' packets are 20 ms apart from t0: the INVITE is the 1st, the
	// ACK to ua-b the 7th and the caller's BYE the 8th.
	t0 := time.Unix(1764806400, 0).UTC()
	at := func(n int) *time.Time { t := t0.Add(time.Duration(n) * 20 * time.Millisecond); return &t }
	want := []runjson.CaptureHealth{{Capture: "bridge",
		Ready: runjson.Ready{ListeningAt: &t0, CallStartAt: *at(1), ConnectAt: at(7), CarriesSIP: true, InviteAndOK: true,
			RTPBothWays: true, OK: true},
		Continuity: runjson.Continuity{Control: "ua-b rtp"},
		Stop:       runjson.StopHealth{IntervalEnd: at(8), OK: true},
		Drops:      runjson.Drops{OK: true}}}
	if !reflect.DeepEqual(r.CaptureHealth, want) {
		t.Errorf("captureHealth\n%+v\nwant\n%+v", r.CaptureHealth, want)
	}
	if incomplete := captureIncomplete(r); len(incomplete) > 0 {
		t.Errorf("captureIncomplete %v of a whole capture", incomplete)
	}
	// G0b reads the same capture from the run directory.
	g0b := runjson.Run{Captures: r.Captures}
	if err := RecordBridgeCalls(&g0b, dir, topology.G0a(), []Call{m01}, nil, nil); err != nil || !reflect.DeepEqual(g0b.CaptureHealth, want) ||
		!reflect.DeepEqual(g0b.Directions, r.Directions) || len(r.Directions) != 2 || !reflect.DeepEqual(g0b.Resolved, r.Resolved) ||
		!reflect.DeepEqual(g0b.NGRequests, r.NGRequests) || g0b.Events != r.Events {
		t.Errorf("RecordBridgeCalls: %v\n%+v\nwant the run's\n%+v", err, g0b, r)
	}
	// Without a set for the caller, only the relay's ports are left out,
	// whichever relay comes first.
	g0b.Resolved.RelayPorts = nil
	top := topology.G0a()
	top.Sets = nil
	for range top.Relays {
		slices.Reverse(top.Relays)
		noSet := runjson.Run{Captures: r.Captures}
		if err := RecordBridgeCalls(&noSet, dir, top, []Call{m01}, nil, nil); err != nil || !reflect.DeepEqual(noSet, g0b) {
			t.Errorf("RecordBridgeCalls without a set, %s first: %v\n%+v\nwant\n%+v", top.Relays[0].Name, err, noSet, g0b)
		}
	}
	whole := r
	whole.Resolved.RelayPorts = nil
	if err := WriteRunJSON(dir, whole); err != nil {
		t.Errorf("run.json without relay ports: %v", err)
	}
	if err := WriteRunJSON(dir, r); err != nil {
		t.Error(err)
	}
}

func TestCaptureHealthNotWhole(t *testing.T) {
	t0 := time.Unix(1764806400, 0).UTC()
	for _, tc := range []struct {
		name string
		edit func(dir string, in *EvidenceInput)
		want func(h runjson.CaptureHealth) bool
	}{
		{"kernel drops", func(dir string, _ *EvidenceInput) {
			_, st, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, "capture/tcpdump.stderr", evidenceStderr(st.Frames, 2))
		}, func(h runjson.CaptureHealth) bool { return !h.Drops.OK && h.Stop.OK }},
		{"signaled 500 ms after the first BYE", func(_ string, in *EvidenceInput) {
			in.Session.Setup.Capture.SignalAt = t0.Add(660 * time.Millisecond)
		}, func(h runjson.CaptureHealth) bool { return h.Drops.OK && !h.Stop.OK }},
	} {
		r, dir := smokeRunIn(t, tc.edit)
		if len(r.CaptureHealth) != 1 || !tc.want(r.CaptureHealth[0]) {
			t.Errorf("%s: captureHealth %+v", tc.name, r.CaptureHealth)
		}
		// Both directions, each with three counts.
		if got := captureIncomplete(r); !slices.Equal(got, slices.Repeat([]runjson.ID{"bridge"}, 6)) {
			t.Errorf("%s: captureIncomplete %v, want bridge in each count", tc.name, got)
		}
		if err := WriteRunJSON(dir, r); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestCaptureHealthNoInvite(t *testing.T) {
	// Kamailio elsewhere: the capture holds no INVITE from the caller to it.
	r, dir := smokeRunIn(t, func(_ string, in *EvidenceInput) {
		in.Topology.Kamailio.IP = netip.MustParseAddr("10.77.10.99")
	})
	// The call is taken to start with the run, so the capture is not ready.
	if len(r.CaptureHealth) != len(r.Captures) || slices.ContainsFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool {
		return h.Ready.OK || !h.Ready.CallStartAt.Equal(r.Start)
	}) {
		t.Errorf("captureHealth %+v without the INVITE, want an entry for each of %d captures, not ready from %s", r.CaptureHealth, len(r.Captures), r.Start)
	}
	if err := WriteRunJSON(dir, r); err != nil {
		t.Error(err)
	}
}

// TestCaptureHealthControl pauses one UA's RTP to the relay for 320 ms
// during the call: only the control UA's counts, the callee's, or in
// T8, whose callee is stopped, the caller's.
func TestCaptureHealthControl(t *testing.T) {
	t0 := time.Unix(1764806400, 0).UTC()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	steps := sipSteps()
	cp := runjson.Capture{ID: "bridge", Start: t0, End: at(5000), Stop: runjson.CaptureStop{Signal: "SIGINT", At: new(at(4000))},
		ImmediateMode: true, StatsPrinted: true, TailComplete: true, KernelDrops: new(0), LastPacketAt: new(at(2030))}
	for _, tc := range []struct {
		name    string
		pause   netip.AddrPort
		control string
		whole   bool
	}{
		{"caller's RTP pauses", rtpLegs.Caller, "ua-b", true},
		{"callee's RTP pauses", rtpLegs.Callee, "ua-b", false},
		{"T8: callee's RTP pauses", rtpLegs.Callee, "ua-a", true},
		{"T8: caller's RTP pauses", rtpLegs.Caller, "ua-a", false},
	} {
		// The INVITE to the ACK from 10 ms, RTP from 100 ms, the BYE at 2 s.
		var udps []capture.UDP
		for i, s := range steps[:7] {
			udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, At: at(10 + 10*i)})
		}
		for ms := 100; ms < 2000; ms += 20 {
			for _, l := range [][2]netip.AddrPort{{rtpLegs.Caller, rtpLegs.RelayForCaller}, {rtpLegs.Callee, rtpLegs.RelayForCallee}} {
				if l[0] != tc.pause || ms < 1000 || ms >= 1300 {
					udps = append(udps, capture.UDP{Src: l[0], Dst: l[1], Payload: []byte{0x80}, At: at(ms)})
				}
			}
		}
		for i, s := range steps[7:] {
			udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, At: at(2000 + 10*i)})
		}
		h, whole := captureHealth(cp, udps, topology.G0a(), m01, rtpLegs, nil, tc.control, time.Time{}, time.Time{})
		if whole != tc.whole || len(h.Continuity.Gaps) > 0 == tc.whole || h.Continuity.Control != tc.control+" rtp" {
			t.Errorf("%s: whole %v, health %+v; want whole %v", tc.name, whole, h, tc.whole)
		}
	}
}

// TestCaptureHealthMarkers has a call with no RTP: the markers before
// and after it stand in for the control traffic.
func TestCaptureHealthMarkers(t *testing.T) {
	t0 := time.Unix(1764806400, 0).UTC()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	steps := sipSteps()
	cp := runjson.Capture{ID: "bridge", Start: t0, End: at(5000), Stop: runjson.CaptureStop{Signal: "SIGINT", At: new(at(4000))},
		ImmediateMode: true, StatsPrinted: true, TailComplete: true, KernelDrops: new(0), LastPacketAt: new(at(3000))}
	mark := func(side string, ms int) capture.UDP {
		return capture.UDP{Src: netip.MustParseAddrPort("10.77.10.30:40000"), Dst: netip.MustParseAddrPort("10.77.10.11:9"),
			Payload: []byte("DRAVOIP-MARK v1 r1 " + side), At: at(ms)}
	}
	markers := []runjson.Marker{{ID: "mark-before", Side: "before", SentAt: at(4)}, {ID: "mark-after", Side: "after", SentAt: at(2999)}}
	for _, tc := range []struct {
		name  string
		after bool
	}{{"both seen", true}, {"no after", false}} {
		udps := []capture.UDP{mark("before", 5)}
		for i, s := range steps[:7] {
			udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, At: at(10 + 10*i)})
		}
		for i, s := range steps[7:] {
			udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, At: at(2000 + 10*i)})
		}
		if tc.after {
			udps = append(udps, mark("after", 3000))
		}
		h, whole := captureHealth(cp, udps, topology.G0a(), m01, rtpLegs, markers, "ua-b", time.Time{}, time.Time{})
		if whole != tc.after || h.Continuity.Control != "" || len(h.Continuity.Gaps) > 0 {
			t.Fatalf("%s: whole %v, health %+v; want whole %v with no control", tc.name, whole, h, tc.after)
		}
		if m := h.Continuity.Markers; m[0].SeenAt == nil || !m[0].SeenAt.Equal(at(5)) || (m[1].SeenAt != nil) != tc.after {
			t.Errorf("%s: markers %+v, want the before one seen at 5 ms", tc.name, m)
		}
	}
	// A capture on the caller's side sees only the marks to ua-a.
	ua, _ := topology.G0a().UA("ua-a")
	toUA := func(side string, ms int) capture.UDP {
		u := mark(side, ms)
		u.Dst = netip.AddrPortFrom(ua.IP, DiscardPort)
		return u
	}
	markers = append(markers, runjson.Marker{ID: UAMarkID("before", "ua-a"), Side: "before", SentAt: at(4)},
		runjson.Marker{ID: UAMarkID("after", "ua-a"), Side: "after", SentAt: at(2999)})
	udps := []capture.UDP{toUA("before", 6)}
	for i, s := range steps {
		udps = append(udps, capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, At: at(10 + 10*i)})
	}
	udps = append(udps, toUA("after", 3001))
	h, whole := captureHealth(cp, udps, topology.G0a(), m01, rtpLegs, markers, "ua-b", time.Time{}, time.Time{})
	if m := h.Continuity.Markers; !whole || len(m) != 2 || m[0].ID != "mark-before-ua-a" || !m[0].SeenAt.Equal(at(6)) || m[1].ID != "mark-after-ua-a" {
		t.Errorf("ua-a's marks: whole %v, markers %+v; want one of each side, ua-a's, the before one seen at 6 ms", whole, m)
	}
}

// captureIncomplete lists the captureIncomplete of every loss count of r.
func captureIncomplete(r runjson.Run) []runjson.ID {
	var out []runjson.ID
	for _, d := range r.Directions {
		out = slices.Concat(out, d.Loss.SenderToRelay.CaptureIncomplete, d.Loss.RelayToReceiver.CaptureIncomplete,
			d.Loss.EndToEnd.CaptureIncomplete)
	}
	return out
}
