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
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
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
	a, _ := network(Input{Topology: topology.G0a()}, []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: directCall()}})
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
	a, _ = network(Input{Topology: topology.G0a()}, []judge.Direction{d}, 20*time.Second, []seen{{Point: Point{ID: "tap-lm-cp"}, udps: directCall()}})
	if j := a.Judgments[0]; j.Kind != judge.SDP || !slices.Equal(j.Evidence, []string{"tap-lm-cp"}) {
		t.Errorf("first judgment %s on %q, want sdp on tap-lm-cp", j.Kind, j.Evidence)
	}
}

// TestNetworkNoPick judges a call whose relay is not known: its SDPs are
// void when one relay explains both, and at least one fails otherwise.
func TestNetworkNoPick(t *testing.T) {
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	relayed := func(offer, answer string) []capture.UDP {
		udps := directCall()
		udps[1].Payload = sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", offer)
		udps[3].Payload = sipMsg("SIP/2.0 200 OK", "1 INVITE", answer)
		return udps
	}
	relay2 := relayed("10.77.10.12:20000", "10.77.10.12:20002")
	noAudio := relayed("10.77.10.12:20000", "10.77.10.12:20002")
	noAudio[3].Payload = bytes.Replace(noAudio[3].Payload, []byte("m=audio"), []byte("m=video"), 1)
	for _, tc := range []struct {
		name   string
		udps   []capture.UDP
		noPick []string
		want   []judge.Result // of the answer to the caller, the offer to the callee
	}{
		{"by relay-2, not the caller's", relay2, []string{"ua-c"}, []judge.Result{judge.Fail, judge.Fail}},
		{"by relay-2, no pick", relay2, []string{"ua-a"}, []judge.Result{judge.Void, judge.Void}},
		{"by no relay, no pick", directCall(), []string{"ua-a"}, []judge.Result{judge.Fail, judge.Fail}},
		{"by two relays, no pick", relayed("10.77.10.11:20000", "10.77.10.12:20002"), []string{"ua-a"}, []judge.Result{judge.Fail, judge.Holds}},
		{"answer without audio, no pick", noAudio, []string{"ua-a"}, []judge.Result{judge.Fail, judge.Fail}},
	} {
		a, _ := network(Input{Topology: topology.G0a(), NoPick: tc.noPick}, []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: tc.udps}})
		for i, j := range a.Judgments[:2] {
			if j.Kind != judge.SDP || j.Result != tc.want[i] {
				t.Errorf("%s: %s %s %q, want sdp %s", tc.name, j.Kind, j.Result, j.Reasons, tc.want[i])
			}
		}
	}

	// RTCP sent to an RTP port is wrong on any relay.
	muxed := append(relay2, capture.UDP{At: t0.Add(6 * time.Second), Src: netip.MustParseAddrPort("10.77.10.21:4000"),
		Dst: netip.MustParseAddrPort("10.77.10.12:20000"), Payload: []byte{0x80, 201, 0, 1, 0, 0, 0, 7}})
	a, _ := network(Input{Topology: topology.G0a(), NoPick: []string{"ua-a"}}, []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: muxed}})
	if !slices.ContainsFunc(a.Judgments, func(j judge.Judgment) bool { return j.Kind == judge.RTCP && j.Result == judge.Fail }) {
		t.Errorf("RTCP on an RTP port, no pick: %+v, want a failed rtcp judgment", a.Judgments)
	}
}

// TestNetworkNoSIP judges a call whose SIP the capture lacks: what rests
// on its SDPs is not measured, so it neither fails nor holds.
func TestNetworkNoSIP(t *testing.T) {
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	udps := directCall()
	a, _ := network(Input{Topology: topology.G0a()}, []judge.Direction{d}, 20*time.Second, []seen{{Point: G0aPoints[0], udps: udps[len(udps)-1:]}})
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

// writePcap writes udps to the pcap at name, in the run directory dir.
func writePcap(t *testing.T, dir, name string, udps []capture.UDP) {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		frame := gopacket.NewSerializeBuffer()
		err := gopacket.SerializeLayers(frame, gopacket.SerializeOptions{FixLengths: true},
			&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()},
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, gopacket.Payload(u.Payload))
		n := len(frame.Bytes())
		if err == nil {
			err = w.WritePacket(gopacket.CaptureInfo{Timestamp: u.At, Length: n, CaptureLength: n}, frame.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A run behind a NAT reads the bridge with the caller's inside address on
// each flow that the capture inside the NAT pairs.
func TestPointsNAT(t *testing.T) {
	dir := t.TempDir()
	u := func(src, dst, payload string) capture.UDP {
		return capture.UDP{Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte(payload)}
	}
	const relay = "10.77.10.11:20000"
	writePcap(t, dir, "capture/nat-inside.pcap", []capture.UDP{u("10.77.11.21:4000", relay, "a"), u(relay, "10.77.11.21:4000", "b")})
	writePcap(t, dir, "capture/bridge.pcap", []capture.UDP{u("10.77.10.21:40002", relay, "a"), u(relay, "10.77.10.21:40002", "b"),
		u("10.77.10.22:4000", relay, "c"), u("10.77.10.21:40006", relay, "d")})
	n, inner, err := nat.Behind(topology.G0a(), "ua-a", nat.Rewrite)
	if err != nil {
		t.Fatal(err)
	}
	pts, sight, err := points(Input{Dir: dir, Topology: g0a.WithUA(topology.G0a(), inner), Points: NATPoints, NAT: &n})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range pts[0].udps {
		got = append(got, x.Src.String()+">"+x.Dst.String())
	}
	want := []string{"10.77.11.21:4000>" + relay, relay + ">10.77.11.21:4000", "10.77.10.22:4000>" + relay, "10.77.10.21:40006>" + relay}
	if pts[0].ID != "bridge" || !slices.Equal(got, want) {
		t.Errorf("point %s has %q, want bridge with %q", pts[0].ID, got, want)
	}
	if len(sight.lost) != 1 || !strings.Contains(sight.lost[0], "10.77.10.21:40006 to "+relay) {
		t.Errorf("flows missing inside: %q, want the one from port 40006", sight.lost)
	}
	if _, _, err := points(Input{Dir: dir, Points: G0aPoints, NAT: &n}); err == nil {
		t.Error("a NAT run without nat-inside read")
	}
}

// TestAnalyzeNATLostFlow judges a call behind a NAT that kept its ports,
// with a stranger's datagram at the relay's tap. A flow that the capture
// inside the NAT lacks changes no judgment and adds one that is void.
func TestAnalyzeNATLostFlow(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	n, inner, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		t.Fatal(err)
	}
	judged := func(lost string) (js []string, void []string) {
		run, pcaps, udps := portBlockG0b(t)
		run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
		run.Events.FaultInjections = 0
		relay := udps["tap-worker-a"][0]
		relay.Src = netip.MustParseAddrPort("10.77.0.99:4000")
		udps["tap-worker-a"] = append(udps["tap-worker-a"], relay)
		var inside []capture.UDP
		for _, id := range []string{"tap-cp", "tap-ua-1"} {
			for i, u := range udps[id] {
				u.Payload = bytes.ReplaceAll(u.Payload, []byte("10.77.0.21"), []byte("10.77.1.21"))
				udps[id][i] = u
				switch n.Outside {
				case u.Src.Addr():
					u.Src = netip.AddrPortFrom(inner.IP, u.Src.Port())
				case u.Dst.Addr():
					u.Dst = netip.AddrPortFrom(inner.IP, u.Dst.Port())
				default:
					continue
				}
				if id != lost {
					inside = append(inside, u)
				}
			}
		}
		udps[NATPoints[1].ID] = inside
		in := g0bRunDir(t, run, append(pcaps, NATPoints[1]), udps)
		in.Oracle, in.NAT, in.Topology = p, &n, g0a.WithUA(in.Topology, inner)
		in.Item, _ = baseline.Find("g0b", "N01", "preserve")
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("lost %q: %v", lost, err)
		}
		for _, j := range res.Seen.Judgments {
			if j.Kind == judge.CaptureCompleteness && j.Result == judge.Void {
				void = append(void, j.Reasons...)
				continue
			}
			js = append(js, fmt.Sprint(j.Kind, j.Direction, j.Result, j.Reasons, j.Evidence))
		}
		return js, void
	}
	whole, void := judged("")
	stranger := func(s string) bool {
		return strings.Contains(s, "fail") && strings.Contains(s, "1 from outside the call, first 10.77.0.99:4000")
	}
	if len(void) > 0 || !slices.ContainsFunc(whole, stranger) {
		t.Fatalf("with every flow: void %q, judgments %q; want the stranger's datagram to fail alone", void, whole)
	}
	for lost, flow := range map[string]string{"tap-ua-1": "10.77.0.21:4000 to 10.77.0.11:20000", "tap-cp": "10.77.0.21:5060 to 10.77.0.10:5060"} {
		js, void := judged(lost)
		if !slices.Equal(js, whole) {
			t.Errorf("without %s inside:\n%s\nwant\n%s", flow, strings.Join(js, "\n"), strings.Join(whole, "\n"))
		}
		if len(void) != 1 || !strings.Contains(void[0], flow) {
			t.Errorf("without %s inside: void for %q", flow, void)
		}
	}
}

// TestUnobserved judges a relay stop pidwatch did not see in a run
// directory, on the call of directCall: ua-b got the relay's packet
// 10 ms before the BYE, ua-a none.
func TestUnobserved(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	udps := directCall()
	bye := sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE", "10.77.10.21:4000")
	udps = append(udps, capture.UDP{At: udps[len(udps)-1].At.Add(10 * time.Millisecond), Src: sipA, Dst: sipKam, Payload: bye})
	writePcap(t, dir, G0aPoints[0].Path, udps)
	if err := os.WriteFile(filepath.Join(dir, "call.json"), []byte(`{"caller":"ua-a","callee":"ua-b","duration":"20s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stop := runjson.Injection{ID: "stop", Kind: "stop-relay", Observer: "pidwatch"}
	r := runjson.Run{Environment: "g0a-podman", Injections: []runjson.Injection{stop},
		Directions: []runjson.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c1", From: "ua-b", To: "ua-a"}}}
	in := Input{Dir: dir, Oracle: p, Topology: topology.G0a(), Points: G0aPoints}
	js, err := Unobserved(in, r)
	var got []string
	for _, j := range js {
		got = append(got, fmt.Sprintf("%s %s %s", j.ID, j.Direction.To, judge.KeyOf(j.Reasons[0])))
	}
	want := []string{"injection-preconditions-1 ua-b observation-requirement/injection-event", "injection-preconditions-2 ua-a sample-tolerance/pre-cut"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("judgments %q (%v), want %q", got, err, want)
	}
	// An observed stop needs none, and nothing is read.
	stop.Observed = true
	r.Injections = []runjson.Injection{stop}
	if js, err := Unobserved(Input{Dir: t.TempDir()}, r); js != nil || err != nil {
		t.Errorf("observed stop: %+v (%v), want none", js, err)
	}
}

// TestUnobservedRelayTap reads the relay's last packet at the relay's
// tap when each host has its own: the relay sent ua-a a packet 10 ms
// before the BYE, which ua-a's tap, behind a netem, had not seen yet.
func TestUnobservedRelayTap(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	udps := directCall()
	at := udps[len(udps)-1].At
	toA := capture.UDP{At: at, Src: netip.MustParseAddrPort("10.77.10.22:4000"), Dst: netip.MustParseAddrPort("10.77.10.21:4000"),
		Payload: append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, 8}, make([]byte, 160)...)}
	points := []Point{{ID: "bridge", Path: "capture/bridge.pcap"}, {ID: "tap-relay", Path: "capture/tap-relay.pcap"},
		{ID: "tap-ua-a", Path: "capture/tap-ua-a.pcap"}, {ID: "tap-ua-b", Path: "capture/tap-ua-b.pcap"}}
	// record writes the captures, with the BYE after the relay's last packet.
	record := func(after time.Duration) {
		bye := capture.UDP{At: at.Add(after), Src: sipA, Dst: sipKam,
			Payload: sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE", "10.77.10.21:4000")}
		for _, pt := range points {
			us := slices.Clone(udps)
			if pt.ID == "tap-relay" {
				us = append(us, toA)
			}
			writePcap(t, dir, pt.Path, append(us, bye))
		}
	}
	record(10 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "call.json"), []byte(`{"caller":"ua-a","callee":"ua-b","duration":"20s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stop := runjson.Injection{ID: "stop", Kind: "stop-relay", Observer: "pidwatch"}
	r := runjson.Run{Environment: "g0b", Injections: []runjson.Injection{stop},
		Directions: []runjson.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c1", From: "ua-b", To: "ua-a"}}}
	in := Input{Dir: dir, Oracle: p, Topology: topology.G0a(), Points: points,
		HostPoints: map[string]string{"relay-1": "tap-relay", "ua-a": "tap-ua-a", "ua-b": "tap-ua-b"}}
	js, err := Unobserved(in, r)
	var got []string
	for _, j := range js {
		got = append(got, fmt.Sprintf("%s %s %s", j.ID, j.Direction.To, judge.KeyOf(j.Reasons[0])))
	}
	want := []string{"injection-preconditions-1 ua-b observation-requirement/injection-event", "injection-preconditions-2 ua-a observation-requirement/injection-event"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("judgments %q (%v), want %q", got, err, want)
	}
	// Without Kamailio's pick the tap may be of another relay, but the stop
	// was not observed on any. The relay stopped forwarding 5 s before the
	// BYE, so the run must not hold as T3's no-stop.
	record(5 * time.Second)
	noStop, _ := baseline.Find("g0b", "T3", "no-stop")
	in.NoPick = []string{"ua-a"}
	want = []string{judge.ObservationInput.Reason("the injection was not observed"), noPick}
	for _, in.Topology.Sets = range []map[string]int{in.Topology.Sets, nil} {
		js, err = Unobserved(in, r)
		if err != nil || len(js) != 2 {
			t.Fatalf("without a pick, sets %v: judgments %+v, %v; want 2", in.Topology.Sets, js, err)
		}
		for _, j := range js {
			if j.Result != judge.InjectionInvalid || !slices.Equal(j.Reasons, want) {
				t.Errorf("without a pick, sets %v: %s %s %q, want injection-invalid with %q", in.Topology.Sets, j.ID, j.Result, j.Reasons, want)
			}
		}
		if o, why := baseline.Outcome(noStop, baseline.Seen{Judgments: js, Premises: noStop.Premises}); o.Holds {
			t.Errorf("without a pick, sets %v: T3 no-stop holds (%s)", in.Topology.Sets, why)
		}
	}
}

// Only a listed caller's judgments change, and they are invalid only for an
// injection that was not observed.
func TestEventsByPick(t *testing.T) {
	in := Input{NoPick: []string{"ua-c"}}
	for _, tc := range []struct {
		caller   string
		observed bool
		want     judge.Result
	}{
		{"ua-a", false, judge.Fail},
		{"ua-c", true, judge.Void},
		{"ua-c", false, judge.InjectionInvalid},
	} {
		ins := []runjson.Injection{{ID: "stop", Observed: tc.observed}}
		js := []judge.Judgment{{Kind: judge.NegativeArrival, Result: judge.Fail, Evidence: []string{"stop"}}}
		if got := in.eventsByPick(ins, tc.caller, js)[0]; got.Result != tc.want {
			t.Errorf("%s, stop observed %v: %s, want %s", tc.caller, tc.observed, got.Result, tc.want)
		}
	}
	if got := in.byPick("ua-a", []judge.Judgment{{Result: judge.Fail}})[0]; got.Result != judge.Fail {
		t.Errorf("byPick of ua-a: %s, want fail", got.Result)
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
	for _, r.Environment = range []runjson.Environment{"g0b", "lab"} {
		if got, want := keys(), []judge.Key{"environment-assumption/clock-infeasible"}; !slices.Equal(got, want) {
			t.Errorf("%s ua-b infeasible: %q, want %q", r.Environment, got, want)
		}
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

// Only G0a's runtime gives a stopped relay a FinishedAt.
func TestInjectionRules(t *testing.T) {
	for env, want := range map[runjson.Environment]bool{"g0a-podman": true, "g0a-docker": true, "g0b": false, "lab": false} {
		if got := injectionRules(runjson.Run{Environment: env}, time.Millisecond); got.FinishedAt != want || got.WidthMax != time.Millisecond {
			t.Errorf("%s: %+v, want FinishedAt %t", env, got, want)
		}
	}
}

func TestUAHealth(t *testing.T) {
	r := runjson.Run{Directions: []runjson.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c1", From: "ua-b", To: "ua-a"}}}
	for _, id := range []runjson.ID{"bridge", "tap-lm-cp", "tap-lm-worker-a", "tap-lm-worker-b", "tap-lm-ua-1", "tap-lm-ua-2"} {
		r.CaptureHealth = append(r.CaptureHealth, runjson.CaptureHealth{Capture: id})
	}
	g0b := sights{hosts: map[string]string{"ua-a": "tap-lm-ua-1", "ua-b": "tap-lm-ua-2", "relay-1": "tap-lm-worker-a"}, first: "tap-lm-cp"}
	for _, tc := range []struct {
		name string
		s    sights
		want []runjson.ID
	}{{"g0b", g0b, []runjson.ID{"tap-lm-ua-1", "tap-lm-ua-2"}}, {"g0a", sights{first: "bridge"}, []runjson.ID{"bridge"}}} {
		var got []runjson.ID
		for _, h := range uaHealth(r, tc.s) {
			got = append(got, h.Capture)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A direction to a UA under netem has netem's delay in its bounds.
func TestNetemBatch(t *testing.T) {
	b := oracle.Batch{DDirMs: map[string]float64{"ua-a/relay-1/ua-b": 40, "ua-b/relay-1/ua-a": 45, "ua-c/relay-2/ua-d": 50},
		Derivation: oracle.Derivation{DDirPriorMs: 100, TotalMs: 900}}
	in := Input{Topology: topology.G0b(), Netem: map[string]time.Duration{"ua-b": 290 * time.Millisecond}}
	cs := []judge.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c2", From: "ua-c", To: "ua-d"}}
	back := judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}
	got := netemBatch(b, in, cs, cs[0], back, cs[1])
	want := map[string]float64{"ua-a/relay-1/ua-b": 330, "ua-b/relay-1/ua-a": 45, "ua-c/relay-2/ua-d": 50}
	if !maps.Equal(got.DDirMs, want) || got.Derivation.DDirPriorMs != 390 || got.Derivation.TotalMs != 1190 {
		t.Errorf("batch %v, %+v; want %v, prior 390 and total 1190", got.DDirMs, got.Derivation, want)
	}
	if b.DDirMs["ua-a/relay-1/ua-b"] != 40 {
		t.Errorf("netemBatch changed the oracle's batch: %v", b.DDirMs)
	}
	if got := netemBatch(b, in, cs, back, cs[1]); !maps.Equal(got.DDirMs, b.DDirMs) || got.Derivation != b.Derivation {
		t.Errorf("directions without netem: %v, %+v", got.DDirMs, got.Derivation)
	}
}

// inDialog is a request of the call of portBlockG0b's sip, as Kamailio
// sends it to ua-b at after the INVITE.
func inDialog(sip []capture.UDP, method, cseq string, at time.Duration) capture.UDP {
	head, _, _ := strings.Cut(string(g0bSIP(method+" sip:ua-b@10.77.0.22 SIP/2.0", "10.77.0.21:4000")), "Content-Type")
	head = strings.Replace(head, "1 INVITE", cseq, 1)
	return capture.UDP{At: sip[0].At.Add(at), Src: sip[1].Src, Dst: sip[1].Dst, Payload: []byte(head + "Content-Length: 0\r\n\r\n")}
}

// TestAnalyzeRTCPLegs judges a run directory of a G0b call by its RTCP at
// relay-1's tap: M01 needs it on each of the four legs.
func TestAnalyzeRTCPLegs(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	const uaA, uaB, forA, forB = "10.77.0.21:4001", "10.77.0.22:4001", "10.77.0.11:20001", "10.77.0.11:20003"
	legs := [][2]string{{uaA, forA}, {forA, uaA}, {uaB, forB}, {forB, uaB}}
	const missing = "rtcp fail content/rtcp-missing: tap-worker-a: no RTCP from "
	none := []string{missing + "10.77.0.21 to 10.77.0.11", missing + "10.77.0.11 to 10.77.0.21",
		missing + "10.77.0.22 to 10.77.0.11", missing + "10.77.0.11 to 10.77.0.22"}
	const drops = "observation-requirement/capture-drops: not ok in run.json"
	const tapDrops = "observation-requirement/capture-drops: tap-worker-a: not ok in run.json"
	const gaps = "observation-requirement/capture-continuity: the start of the call is not known, so gaps were not looked for"
	const tapGaps = "observation-requirement/capture-continuity: tap-worker-a: the start of the call is not known, so gaps were not looked for"
	for _, tc := range []struct {
		name, caseID string
		legs         [][2]string // with RTCP at relay-1's tap
		at           time.Duration
		dropped      int // packets the kernel dropped there
		noACK        bool
		want         []string
	}{
		{"four legs", "M01", legs, 25 * time.Second, 0, false, nil},
		{"no RTCP from the relay to ua-b", "M01", legs[:3], 25 * time.Second, 0, false, none[3:]},
		{"no RTCP", "M01", nil, 0, 0, false, none},
		{"RTCP before the ACK only", "M01", legs, 1050 * time.Millisecond, 0, false, none},
		{"RTCP after the BYE only", "M01", legs, 31 * time.Second, 0, false, none},
		{"no RTCP from the relay to ua-b, and no ACK", "M01", legs[:3], 25 * time.Second, 0, true, []string{"packets void " + tapGaps, "rtcp void " + gaps, "capture-completeness void " + gaps}},
		{"no RTCP in a capture with a drop", "M01", nil, 0, 1, false, []string{"packets void " + tapDrops, "rtcp void " + tapDrops, "rtcp void " + drops, "capture-completeness void " + drops}},
		{"no RTCP in crosstalk", "crosstalk", nil, 0, 0, false, nil},
	} {
		run, pcaps, udps := portBlockG0b(t)
		run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
		run.Events.FaultInjections = 0
		c, h := run.Captures[0], run.CaptureHealth[0]
		c.ID, h.Capture = "tap-worker-a", "tap-worker-a"
		c.KernelDrops, h.Drops.OK = &tc.dropped, tc.dropped == 0
		if tc.noACK {
			h.Ready.ConnectAt = nil
		}
		run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
		for i := range run.Directions {
			if l := &run.Directions[i].Loss; tc.dropped > 0 {
				for _, x := range []*runjson.LossResult{&l.SenderToRelay, &l.RelayToReceiver, &l.EndToEnd} {
					x.CaptureIncomplete = append(x.CaptureIncomplete, "tap-worker-a")
				}
			}
		}

		sip := udps["tap-cp"]
		if !tc.noACK {
			sip = append(sip, inDialog(sip, "ACK", "1 ACK", 1100*time.Millisecond))
		}
		sip = append(sip, inDialog(sip, "BYE", "2 BYE", 30*time.Second))
		udps["tap-cp"] = sip
		for _, l := range tc.legs {
			udps["tap-worker-a"] = append(udps["tap-worker-a"], capture.UDP{At: sip[0].At.Add(tc.at),
				Src: netip.MustParseAddrPort(l[0]), Dst: netip.MustParseAddrPort(l[1]), Payload: []byte{0x80, 201, 0, 1, 0, 0, 0, 7}})
		}
		in := g0bRunDir(t, run, pcaps, udps)
		in.Oracle, in.Item = p, baseline.Item{CaseID: tc.caseID}
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		// The SDPs name relay-1, so its tap shows the legs without the pick too.
		in.NoPick = []string{"ua-a"}
		unpicked, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s, no pick: %v", tc.name, err)
		}
		if got, want := rtcpOf(unpicked), rtcpOf(res); !slices.Equal(got, want) {
			t.Errorf("%s, no pick: rtcp judgments %q, want %q", tc.name, got, want)
		}
		var got []string
		for _, j := range res.Analysis.Judgments {
			for _, r := range j.Reasons {
				k := judge.KeyOf(r)
				if (k == judge.ContentRTCPMissing || j.Kind == judge.CaptureCompleteness) && j.EvidenceFrom.IsZero() {
					t.Errorf("%s: %s has no start of its evidence", tc.name, j.ID)
				}
				if k == judge.ContentRTCPMissing || k == judge.ObservationCaptureDrops || k == judge.ObservationCaptureContinuity {
					got = append(got, fmt.Sprintf("%s %s %s", j.Kind, j.Result, r))
				}
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q, want %q", tc.name, got, tc.want)
		}
	}
}

// rtcpOf returns the rtcp judgments of res.
func rtcpOf(res Result) []string {
	var out []string
	for _, j := range res.Analysis.Judgments {
		if j.Kind == judge.RTCP {
			out = append(out, fmt.Sprintf("%s %q %q", j.Result, j.Evidence, j.Reasons))
		}
	}
	return out
}

// Without Kamailio's pick, the tap of the relay that both SDPs name shows
// whether each leg has RTCP. With SDPs of two relays, no tap does.
func TestAnalyzeRTCPLegsNoPick(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	const uaA, uaB, forA, forB = "10.77.0.21:4001", "10.77.0.22:4001", "10.77.0.12:20001", "10.77.0.12:20003"
	legs := [][2]string{{uaA, forA}, {forA, uaA}, {uaB, forB}, {forB, uaB}}
	for _, tc := range []struct {
		name string
		legs [][2]string
		both bool // both SDPs name relay-2, or only that to ua-b
		want string
	}{
		{"four legs through relay-2", legs, true, `holds ["tap-worker-b"] []`},
		{"three legs through relay-2", legs[:3], true, `fail ["tap-worker-b"] ["content/rtcp-missing: tap-worker-b: no RTCP from 10.77.0.12 to 10.77.0.22"]`},
		{"SDPs of two relays", legs[:3], false, fmt.Sprintf(`void ["tap-worker-a"] [%q]`, noPick)},
	} {
		run, pcaps, udps := portBlockG0b(t)
		run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
		run.Events.FaultInjections = 0
		c, h := run.Captures[0], run.CaptureHealth[0]
		for _, id := range []runjson.ID{"tap-worker-a", "tap-worker-b"} {
			c.ID, h.Capture = id, id
			run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
		}
		sip := udps["tap-cp"]
		for i := range sip {
			if tc.both || i < 2 {
				sip[i].Payload = bytes.ReplaceAll(sip[i].Payload, []byte("10.77.0.11"), []byte("10.77.0.12"))
			}
		}
		udps["tap-cp"] = append(sip, inDialog(sip, "ACK", "1 ACK", 1100*time.Millisecond), inDialog(sip, "BYE", "2 BYE", 30*time.Second))
		for _, l := range tc.legs {
			udps["tap-worker-b"] = append(udps["tap-worker-b"], capture.UDP{At: sip[0].At.Add(25 * time.Second),
				Src: netip.MustParseAddrPort(l[0]), Dst: netip.MustParseAddrPort(l[1]), Payload: []byte{0x80, 201, 0, 1, 0, 0, 0, 7}})
		}
		in := g0bRunDir(t, run, append(pcaps, Point{ID: "tap-worker-b", Path: "capture/worker-b.pcap"}), udps)
		in.HostPoints["relay-2"], in.NoPick = "tap-worker-b", []string{"ua-a"}
		in.Oracle, in.Item = p, baseline.Item{CaseID: "M01"}
		if err := errors.Join(os.MkdirAll(filepath.Join(in.Dir, "ng"), 0o755), os.WriteFile(filepath.Join(in.Dir, g0a.QueryFile("ua-a")), []byte(reply), 0o644)); err != nil {
			t.Fatal(err)
		}
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := rtcpOf(res); !slices.Contains(got, tc.want) {
			t.Errorf("%s: rtcp judgments %q, want %s", tc.name, got, tc.want)
		}
		// The reply says that the relay transcodes.
		transcoded := slices.ContainsFunc(res.Analysis.Judgments, func(j judge.Judgment) bool { return j.Kind == judge.NoTranscoding && j.Result == judge.Fail })
		if transcoded != tc.both {
			t.Errorf("%s: transcoding by the NG query failed %t, want %t", tc.name, transcoded, tc.both)
		}
	}
}

// A capture that cannot be read is void, and nothing holds by what it does
// not show, while a violation in another capture still fails.
func TestAnalyzeNoCapture(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	direct := capture.UDP{Src: netip.MustParseAddrPort("10.77.0.21:4000"), Dst: netip.MustParseAddrPort("10.77.0.22:4000"), Payload: append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, 7}, make([]byte, 160)...)}
	plain := strings.NewReplacer("9:PCMA/8000", "9:PCMU/8000", "11:transcoding", "4:recv").Replace(reply)
	for _, tc := range []struct {
		name, tap string
		empty     bool
		direct    bool // a packet between the UAs at ua-1's tap
	}{
		{"a UA's tap missing", "tap-ua-2", false, false},
		{"a UA's tap empty", "tap-ua-2", true, false},
		{"a UA's tap missing, a direct packet at the other", "tap-ua-2", false, true},
		{"the relay's tap missing, a direct packet at a UA's", "tap-worker-a", false, true},
		{"Kamailio's tap missing", "tap-cp", false, false},
	} {
		run, pcaps, udps := portBlockG0b(t)
		run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
		run.Events.FaultInjections = 0
		c, h := run.Captures[0], run.CaptureHealth[0]
		for _, id := range []runjson.ID{"tap-worker-a", "tap-ua-1", "tap-ua-2"} {
			if !slices.ContainsFunc(run.Captures, func(c runjson.Capture) bool { return c.ID == id }) {
				c.ID, h.Capture = id, id
				run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
			}
		}
		sip := udps["tap-cp"]
		udps["tap-cp"] = append(sip, inDialog(sip, "ACK", "1 ACK", 1100*time.Millisecond), inDialog(sip, "BYE", "2 BYE", 30*time.Second))
		if tc.direct {
			direct.At = sip[0].At.Add(10 * time.Second)
			udps["tap-ua-1"] = append(udps["tap-ua-1"], direct)
		}
		in := g0bRunDir(t, run, pcaps, udps)
		in.Oracle, in.Item = p, baseline.Item{CaseID: "M01"}
		// The relay says that it does not transcode.
		if err := errors.Join(os.MkdirAll(filepath.Join(in.Dir, "ng"), 0o755), os.WriteFile(filepath.Join(in.Dir, g0a.QueryFile("ua-a")), []byte(plain), 0o644)); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(in.Dir, pcaps[slices.IndexFunc(pcaps, func(p Point) bool { return p.ID == tc.tap })].Path)
		if tc.empty {
			err = os.WriteFile(file, nil, 0o644)
		} else {
			err = os.Remove(file)
		}
		if err != nil {
			t.Fatal(err)
		}
		res, err := Analyze(in)
		if err != nil {
			t.Errorf("%s: Analyze() = %v, want it judged", tc.name, err)
			continue
		}
		void, failed := false, false
		for _, j := range res.Analysis.Judgments {
			void = void || j.Kind == judge.CaptureCompleteness && j.Result == judge.Void && slices.Contains(j.Evidence, tc.tap) && strings.Contains(j.Reasons[0], "capture "+tc.tap)
			failed = failed || j.Kind == judge.Packets && j.Result == judge.Fail && slices.Contains(j.Evidence, "tap-ua-1")
			if slices.Contains(j.Evidence, tc.tap) && j.Result == judge.Holds {
				t.Errorf("%s: %+v, want it void", tc.name, j)
			}
		}
		if !void || failed != tc.direct {
			t.Errorf("%s: void for the capture %t, packets failed %t; want true, %t", tc.name, void, failed, tc.direct)
		}
		// An item that lacks a judgment for it is no fault of the oracle.
		in.Item = baseline.Item{CaseID: "M20", Declared: "negative"}
		if res, err = Analyze(in); err != nil {
			t.Fatal(err)
		}
		want := baseline.Uncounted
		if tc.direct {
			want = baseline.Keep
		}
		if a := baseline.Next(in.Item, baseline.RunResult{Judgments: res.Seen.Judgments, NotCounted: reasonStrings(res.Outcome.NotCounted)}, nil); a.Decision != want {
			t.Errorf("%s: M20 not counted for %q, then %v (%s), want %v", tc.name, res.Outcome.NotCounted, a.Decision, a.Why, want)
		}
		if _, _, err := Calibrate(in, nil, calib.Gate{}); err == nil || !strings.Contains(err.Error(), "capture "+tc.tap) {
			t.Errorf("%s: Calibrate() = %v, want the capture named", tc.name, err)
		}
	}
}
