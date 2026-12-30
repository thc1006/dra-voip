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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// at is second s of F01's test run.
func at(s float64) time.Time {
	return time.Unix(1000, 0).Add(time.Duration(s * float64(time.Second))).UTC()
}

// fromRelay is a datagram that relay-1 sent to ua at second s.
func fromRelay(ua string, s float64) capture.UDP {
	src, dst := "10.0.0.9:20000", "10.0.0.2:4000"
	if ua == "ua-b" {
		src, dst = "10.0.0.9:20002", "10.0.0.3:4000"
	}
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst)}
}

// loss is the direction from one UA to another, lost of its 100 packets lost.
func loss(from, to string, lost int) runjson.Direction {
	return runjson.Direction{From: runjson.Name(from), To: runjson.Name(to), Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Lost: lost, Denominator: 100}}}
}

var errUnread = errors.New("event line 3: unexpected end of JSON input")

// killed is an F01 run in which relay-a's RTPengine was killed at 20 s
// of two calls from 10 s to 40 s, and relay-a's media stopped then.
func killed() Killed {
	return Killed{
		Calls: runjson.Run{
			Start: at(8), End: at(45),
			UAs: []runjson.UA{{Name: "ua-a", Argv: []string{"--ip-addr=10.0.0.2"}}, {Name: "ua-b", Argv: []string{"--ip-addr=10.0.0.3"}}},
			Resolved: runjson.Resolved{RelayPorts: []runjson.RelayPort{
				{Relay: "relay-1", UA: "ua-a", Component: "rtp", Port: 20000}, {Relay: "relay-1", UA: "ua-b", Component: "rtp", Port: 20002},
				{Relay: "relay-2", UA: "ua-c", Component: "rtp", Port: 20000}}},
			NGRequests: []runjson.NGRequest{
				{At: at(10), Relay: "relay-1", Command: "answer"}, {At: at(10), Relay: "relay-2", Command: "answer"},
				{At: at(40), Relay: "relay-1", Command: "delete"}, {At: at(40), Relay: "relay-2", Command: "delete"}},
			Directions:    []runjson.Direction{loss("ua-a", "ua-b", 60), loss("ua-b", "ua-a", 60), loss("ua-c", "ua-d", 0), loss("ua-d", "ua-c", 0)},
			Smoke:         []runjson.SmokeCheck{{Name: "capture drops", OK: true}, {Name: "rtp relay-1 to ua-b", OK: false}, {Name: "ua-c's call rtp relay-2 to ua-d", OK: true}},
			CaptureHealth: []runjson.CaptureHealth{wholeBridge(at(40))},
		},
		UDPs:       []capture.UDP{fromRelay("ua-a", 11), fromRelay("ua-b", 11), fromRelay("ua-a", 20.1), fromRelay("ua-b", 20.2)},
		Marks:      map[string]time.Time{"kill": at(20), "killed": at(20.1)},
		RTPengines: 1,
		Record:     []events.Event{{Kind: "block-state", Realtime: at(5).UnixNano(), Data: []byte(`{"block":"b2","from":"","to":"Starting"}`)}},
		BlockA:     "b1",
		BlockB:     "b2",
	}
}

func TestF01Calls(t *testing.T) {
	tests := []struct {
		name   string
		judge  func(Killed) g1.Observation
		change func(*Killed)
		want   runjson.JudgmentResult
	}{
		{name: "setup", judge: F01Precondition, change: func(*Killed) {}, want: "holds"},
		{name: "no marks", judge: F01Precondition, change: func(k *Killed) { k.Marks = nil }, want: "void"},
		{name: "no RTPengine", judge: F01Precondition, change: func(k *Killed) { k.RTPengines = 0 }, want: "void"},
		{name: "two RTPengines, no media and no smoke check", judge: F01Precondition, change: func(k *Killed) { k.RTPengines, k.UDPs, k.Calls.Smoke = 2, nil, nil }, want: "holds"},
		{name: "kill inside the calls", judge: KillInCalls, change: func(*Killed) {}, want: "holds"},
		{name: "relay-2 answered after the kill", judge: KillInCalls, change: func(k *Killed) { k.Calls.NGRequests[1].At = at(21) }, want: "void"},
		{name: "a delete before the kill ended", judge: KillInCalls, change: func(k *Killed) { k.Calls.NGRequests[3].At = at(20.05) }, want: "void"},
		{name: "one RTPengine", judge: OneRTPengine, change: func(*Killed) {}, want: "holds"},
		{name: "two RTPengines", judge: OneRTPengine, change: func(k *Killed) { k.RTPengines = 2 }, want: "fail"},
		{name: "no RTPengine listed", judge: OneRTPengine, change: func(k *Killed) { k.RTPengines = 0 }, want: "void"},
		{name: "no killed mark", judge: MediaStopped, change: func(k *Killed) { delete(k.Marks, "killed") }, want: "void"},
		{name: "media stopped", judge: MediaStopped, change: func(*Killed) {}, want: "holds"},
		{name: "media went on", judge: MediaStopped, change: func(k *Killed) { k.UDPs = append(k.UDPs, fromRelay("ua-b", 20.7)) }, want: "fail"},
		{name: "media went on, capture check failed", judge: MediaStopped, change: func(k *Killed) {
			k.UDPs, k.Calls.Smoke[0].OK = append(k.UDPs, fromRelay("ua-b", 20.7)), false
		}, want: "fail"},
		{name: "no media to ua-b before the kill", judge: MediaStopped, change: func(k *Killed) { k.UDPs = k.UDPs[2:] }, want: "void"},
		{name: "capture check failed", judge: MediaStopped, change: func(k *Killed) { k.Calls.Smoke[0].OK = false }, want: "void"},
		{name: "no smoke check", judge: MediaStopped, change: func(k *Killed) { k.Calls.Smoke = nil }, want: "void"},
		{name: "other call", judge: OtherCall, change: func(*Killed) {}, want: "holds"},
		{name: "other call lost a packet", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions[3].Loss.EndToEnd.Lost = 1 }, want: "fail"},
		{name: "other call lost a packet, bridge capture not ready", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Ready.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, bridge capture not stopped well", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Stop.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth[0].Drops.OK = 1, false
		}, want: "void"},
		{name: "other call lost a packet, no bridge capture", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Directions[3].Loss.EndToEnd.Lost, k.Calls.CaptureHealth = 1, nil
		}, want: "void"},
		{name: "other call lost nothing, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "void"},
		{name: "relay-b's block moved, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Record = append(k.Record, state("b2", 21, "Starting", "Cleaning"))
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "fail"},
		{name: "ua-c's check failed, bridge capture with drops", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", OK: false})
			k.Calls.CaptureHealth[0].Drops.OK = false
		}, want: "fail"},
		{name: "other call's check failed", judge: OtherCall, change: func(k *Killed) { k.Calls.Smoke[2].OK = false }, want: "fail"},
		{name: "ua-c's check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", OK: false})
		}, want: "fail"},
		{name: "ua-d's check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-d crosstalk", OK: false})
		}, want: "fail"},
		{name: "ua-c's call in Kamailio's log", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", OK: false})
		}, want: "fail"},
		{name: "relay-b's block moved", judge: OtherCall, change: func(k *Killed) {
			k.Record = append(k.Record, events.Event{Kind: "block-state", Realtime: at(21).UnixNano(), Data: []byte(`{"block":"b2","from":"Starting","to":"Cleaning"}`)})
		}, want: "fail"},
		{name: "node log not read whole", judge: OtherCall, change: func(k *Killed) { k.Unread = g1.Unread{nodeLogFile: errUnread} }, want: "void"},
		{name: "relay-b's block moved, node log not read whole", judge: OtherCall, change: func(k *Killed) {
			k.Record, k.Unread = append(k.Record, state("b2", 21, "Starting", "Cleaning")), g1.Unread{nodeLogFile: errUnread}
		}, want: "fail"},
		{name: "ua-c's call's Kamailio log not read", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", Error: "open out/logs/dravoip-g0a-kamailio.log: no such file or directory"})
		}, want: "void"},
		{name: "relay-b's block moved, capture check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke[0].OK = false
			k.Record = append(k.Record, state("b2", 21, "Starting", "Cleaning"))
		}, want: "fail"},
		{name: "other call lost a packet, capture check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke[0].OK, k.Calls.Smoke[2].OK, k.Calls.Directions[3].Loss.EndToEnd.Lost = false, false, 1
		}, want: "void"},
		{name: "ua-c heard the first call, capture check failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke[0].OK = false
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c crosstalk"})
		}, want: "fail"},
		{name: "ua-c's recording is empty", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c recording"}, runjson.SmokeCheck{Name: "ua-c tone"}, runjson.SmokeCheck{Name: "ua-c crosstalk"})
		}, want: "void"},
		{name: "ua-c's recording is empty, ua-d heard the first call", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c recording"}, runjson.SmokeCheck{Name: "ua-d crosstalk"})
		}, want: "fail"},
		{name: "ua-c has no tone, run failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "run"}, runjson.SmokeCheck{Name: "ua-c tone"})
		}, want: "void"},
		{name: "no smoke check of the other call", judge: OtherCall, change: func(k *Killed) { k.Calls.Smoke = nil }, want: "void"},
		{name: "ua-c's recording failed", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c recording", OK: false})
		}, want: "void"},
		{name: "ua-c's check not judged", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c tone", Error: "not judged"})
		}, want: "void"},
		{name: "ua-c's call's Kamailio log cut", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", Error: "not judged"})
		}, want: "void"},
		{name: "other call lost a packet, its Kamailio log cut", judge: OtherCall, change: func(k *Killed) {
			k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call kamailio log", Error: "not judged"})
			k.Calls.Directions[3].Loss.EndToEnd.Lost = 1
		}, want: "fail"},
		{name: "other call not estimated", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions[2].Loss.EndToEnd.Denominator = 0 }, want: "void"},
		{name: "other call missing", judge: OtherCall, change: func(k *Killed) { k.Calls.Directions = k.Calls.Directions[:2] }, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := killed()
			tt.change(&k)
			if got := tt.judge(k); got.Result != tt.want {
				t.Errorf("%s = %s %q, want %s", got.Kind, got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// TestF01CutCapture has a failed check of ua-c's call beside a failed
// capture check: a wrong packet that was captured fails the run.
func TestF01CutCapture(t *testing.T) {
	c, d, r2, r1 := netip.MustParseAddr("10.0.0.4"), netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("10.0.0.9"), netip.MustParseAddr("10.0.0.8")
	top := topology.Topology{SIPPort: 5060, Sets: map[string]int{"ua-c": 2},
		UAs: []topology.UA{{Host: topology.Host{Name: "ua-c", IP: c}, Tone: 2}, {Host: topology.Host{Name: "ua-d", IP: d}, Tone: 3}},
		Relays: []topology.Relay{{Host: topology.Host{Name: "relay-1", IP: r1}, SetID: 1, MediaMin: 20000, MediaMax: 20099},
			{Host: topology.Host{Name: "relay-2", IP: r2}, SetID: 2, MediaMin: 20000, MediaMax: 20099}}}
	udps := []capture.UDP{{Src: netip.AddrPortFrom(c, 4000), Dst: netip.AddrPortFrom(d, 4000)}, {Src: netip.AddrPortFrom(c, 4000), Dst: netip.AddrPortFrom(r1, 20000)}}
	tests := []struct {
		check, err string
		want       runjson.JudgmentResult
	}{
		{"rtp relay-2 to ua-c", "2 SSRCs on UDP a to b", "fail"},
		{"rtp ua-c to relay-2", "3 packets on UDP a to b with payload type 8, want 0 (PCMU)", "fail"},
		{"rtp ua-c to relay-2", "3 packets on UDP a to b with no payload", "fail"},
		{"rtp ua-c to relay-2", "the SDP named a, not a media port of relay-2", "fail"},
		{"sip offer to callee", "INVITE from a to b has c=10.0.0.8, want relay-2's 10.0.0.9", "fail"},
		{"sip offer to callee", "INVITE from a to b has port 9, outside 20000 to 20099", "fail"},
		{"sip offer from caller", "INVITE from a to b names 10.0.0.8:4000, want ua-c's 10.0.0.4:4000", "fail"},
		{"sip caller user", `the INVITE's From user is "ua-a", want "ua-c"`, "fail"},
		{"sip answer from callee", `200 from a to b: no SDP: Content-Type is "text/plain"`, "fail"},
		{"sip answer from callee", "200 from a to b: no audio stream in the SDP", "fail"},
		{"sip no failure response", "the caller got 503 to its INVITE", "fail"},
		{"sip one invite transaction", "out of scope: another INVITE transaction, CSeq 2, from a to b", "fail"},
		{"sip no stray message", "CSeq 1 INVITE from a to b is on no hop of the call", "fail"},
		{"ng offer", "2 offers to relay-2, want 1", "fail"},
		{"ng other relays", "commands to other relays: offer to a", "fail"},
		{"ng offer", "0 offers to relay-2, want 1", "void"},
		{"sip no failure response", "no INVITE from a to b", "void"},
		{"rtp ua-c to relay-2", "no RTP on UDP a to b", "void"},
		{"rtp no direct path", "not judged", "void"},
		{"rtp no direct path", "capture not read: EOF", "void"},
		{"kamailio log", "kamailio logged G0-FAIL ci=c", "fail"},
		{"kamailio log", "the kamailio log has no G0-READY", "void"},
	}
	for _, ch := range g0a.CheckRTP(udps, capture.Stats{}, top, g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 30 * time.Second}, g0a.Legs{}) {
		if ch.Name == "rtp no direct path" || ch.Name == "rtp no other relay" {
			tests = append(tests, struct {
				check, err string
				want       runjson.JudgmentResult
			}{ch.Name, fmt.Sprint(ch.Err), "fail"})
		}
	}
	for _, tt := range tests {
		k := killed()
		k.Calls.Smoke = []runjson.SmokeCheck{{Name: "capture drops"}, {Name: "ua-c's call sip caller user", OK: true}, {Name: "ua-c's call " + tt.check, Error: tt.err}}
		if got := OtherCall(k); got.Result != tt.want || !strings.Contains(fmt.Sprint(got.Reasons), "capture drops") {
			t.Errorf("OtherCall() with %s: %s = %s %q, want %s", tt.check, tt.err, got.Result, got.Reasons, tt.want)
		}
	}
	// Without the call's INVITE, Kamailio's line may be of the other call.
	k := killed()
	k.Calls.Smoke = []runjson.SmokeCheck{{Name: "capture drops"}, {Name: "ua-c's call sip caller user"}, {Name: "ua-c's call kamailio log", Error: "kamailio logged G0-FAIL ci=a"}}
	if got := OtherCall(k); got.Result != "void" {
		t.Errorf("OtherCall() without ua-c's INVITE = %s %q, want void", got.Result, got.Reasons)
	}
}

// TestF01DroppedCapture has a failed check of ua-c's call beside a bridge
// capture that is not whole, though each capture check passed: a message that
// was not seen may have been lost, and any other fault fails the run.
func TestF01DroppedCapture(t *testing.T) {
	for _, tt := range []struct {
		check, err string
		invite     bool
		want       runjson.JudgmentResult
	}{
		{"sip bye answered", "no 200 from a to b for the caller's BYE", true, "void"},
		{"sip bye answered", "the callee did not answer the caller's BYE that a relayed", true, "void"},
		{"ng answer", "no answer to relay-2", true, "void"},
		{"ng delete", "delete 7_1: no ok reply from relay-2", true, "void"},
		{"ng offer", "2 offers to relay-2, want 1", true, "fail"},
		{"sip no failure response", "the caller got 503 to its INVITE", true, "fail"},
		{"rtp ua-c to relay-2", "9 distinct packets on UDP a to b, want at least 50", true, "void"},
		{"rtp ua-c to relay-2", "RTP timestamps on UDP a to b span 160, want at least 7840", true, "fail"},
		{"sip no stray message", "SIP datagrams that did not parse: 1", true, "fail"},
		{"ng answer", "no answer to relay-2\nNG datagrams that did not parse: 1", true, "fail"},
		{"sip offer to callee", `INVITE from a to b: sdp: bad c= line "IN"`, true, "fail"},
		{"kamailio log", "kamailio logged G0-FAIL ci=c", true, "fail"},
		{"kamailio log", "kamailio logged G0-FAIL ci=a", false, "void"},
		{"kamailio log", "the kamailio log has no G0-READY", true, "fail"},
	} {
		for _, dropped := range []bool{false, true} {
			k := killed()
			k.Calls.CaptureHealth[0].Drops.OK = !dropped
			k.Calls.Smoke = []runjson.SmokeCheck{{Name: "capture drops", OK: true}, {Name: "ua-c's call sip caller user", OK: tt.invite}, {Name: "ua-c's call " + tt.check, Error: tt.err}}
			want := tt.want
			if !dropped {
				want = "fail"
			}
			if got := OtherCall(k); got.Result != want || !strings.Contains(fmt.Sprint(got.Reasons), tt.err) {
				t.Errorf("OtherCall() with %s: %s, dropped %t = %s %q, want %s", tt.check, tt.err, dropped, got.Result, got.Reasons, want)
			}
		}
	}
}

// state is the event line of block b going from one state to another at
// second s of F01's test run.
func state(b string, s float64, from, to string) events.Event {
	d, _ := json.Marshal(map[string]string{"block": b, "from": from, "to": to})
	return events.Event{Kind: "block-state", Realtime: at(s).UnixNano(), Data: d}
}

// relayA is relay-a's Pod of uid in phase, with its relay container
// ended as term says, if not nil.
func relayA(uid types.UID, phase corev1.PodPhase, term *corev1.ContainerStateTerminated) corev1.Pod {
	p := corev1.Pod{Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Terminated: term}}}}}
	p.Name, p.UID = "relay-a", uid
	return p
}

// ended is relay-a's end in F01's test run, which then had block b1
// Starting from 5 s, Cleaning at 21 s and Cooling at 22 s.
func ended() Killed {
	k := killed()
	k.Pods = []corev1.Pod{relayA("p1", corev1.PodRunning, nil),
		relayA("p1", corev1.PodFailed, &corev1.ContainerStateTerminated{ExitCode: 1, Message: "rtpengine exited: signal: killed"})}
	k.Whole, k.EndReason = true, "RelayEnded"
	k.Record = append(k.Record, state("b1", 5, "", "Starting"), state("b1", 21, "Starting", "Cleaning"), state("b1", 22, "Cleaning", "Cooling"))
	return k
}

func TestF01End(t *testing.T) {
	serving := func(k *Killed) {
		k.Record = []events.Event{state("b1", 5, "Starting", "Serving"), state("b1", 21, "Serving", "Quarantined")}
		k.EndReason = "UnplannedEnd"
		k.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}}
	}
	tests := []struct {
		name   string
		judge  func(Killed) g1.Observation
		change func(*Killed)
		want   runjson.JudgmentResult
	}{
		{name: "relay ended", judge: RelayEnd, change: func(*Killed) {}, want: "holds"},
		{name: "watch cut", judge: RelayEnd, change: func(k *Killed) { k.Whole = false }, want: "void"},
		{name: "watch cut, restarted", judge: RelayEnd, change: func(k *Killed) {
			k.Whole, k.Pods[1].Status.ContainerStatuses[0].RestartCount = false, 1
		}, want: "fail"},
		{name: "no relay-a", judge: RelayEnd, change: func(k *Killed) { k.Pods = nil }, want: "void"},
		{name: "still running", judge: RelayEnd, change: func(k *Killed) { k.Pods = k.Pods[:1] }, want: "fail"},
		{name: "container ended, Pod not failed", judge: RelayEnd, change: func(k *Killed) { k.Pods[1].Status.Phase = corev1.PodRunning }, want: "fail"},
		{name: "restarted", judge: RelayEnd, change: func(k *Killed) { k.Pods[1].Status.ContainerStatuses[0].RestartCount = 1 }, want: "fail"},
		{name: "ended for another cause", judge: RelayEnd, change: func(k *Killed) {
			k.Pods[1].Status.ContainerStatuses[0].State.Terminated.Message = "gate: closed"
		}, want: "fail"},
		{name: "created again", judge: RelayEnd, change: func(k *Killed) { k.Pods = append(k.Pods, relayA("p2", corev1.PodPending, nil)) }, want: "fail"},
		{name: "Starting block cleaned", judge: BlockEnd, change: func(*Killed) {}, want: "holds"},
		{name: "Serving block quarantined", judge: BlockEnd, change: serving, want: "holds"},
		{name: "Serving block without its BlockQuarantine", judge: BlockEnd, change: func(k *Killed) { serving(k); k.Quarantines = nil }, want: "fail"},
		{name: "Serving block cleaned", judge: BlockEnd, change: func(k *Killed) {
			serving(k)
			k.Record[1] = state("b1", 21, "Serving", "Cleaning")
		}, want: "fail"},
		{name: "another end reason", judge: BlockEnd, change: func(k *Killed) { k.EndReason = "PlannedEnd" }, want: "fail"},
		{name: "never left Starting", judge: BlockEnd, change: func(k *Killed) { k.Record = k.Record[:2] }, want: "fail"},
		{name: "never left Starting, node log not read whole", judge: BlockEnd, change: func(k *Killed) {
			k.Record, k.EndReason, k.Unread = k.Record[:2], "PlannedEnd", g1.Unread{nodeLogFile: errUnread}
		}, want: "void"},
		{name: "a move not read", judge: BlockEnd, change: func(k *Killed) {
			k.Record[2], k.Unread = state("b1", 21, "Quarantined", "Cleaning"), g1.Unread{nodeLogFile: errUnread}
		}, want: "void"},
		{name: "Starting block cleaned, the rest not read", judge: BlockEnd, change: func(k *Killed) { k.Unread = g1.Unread{nodeLogFile: errUnread} }, want: "holds"},
		{name: "Starting block quarantined, the rest not read", judge: BlockEnd, change: func(k *Killed) {
			k.Record[2], k.Unread = state("b1", 21, "Starting", "Quarantined"), g1.Unread{nodeLogFile: errUnread}
		}, want: "fail"},
		{name: "Draining at the kill", judge: BlockEnd, change: func(k *Killed) {
			k.Record = []events.Event{state("b1", 5, "Serving", "Draining"), state("b1", 21, "Draining", "Quarantined")}
		}, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := ended()
			tt.change(&k)
			if got := tt.judge(k); got.Result != tt.want {
				t.Errorf("%s = %s %q, want %s", got.Kind, got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// writePcap writes udps to the Ethernet pcap at file.
func writePcap(t *testing.T, file string, udps []capture.UDP) {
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
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, gopacket.Payload("rtp"))
		n := len(frame.Bytes())
		if err == nil {
			err = w.WritePacket(gopacket.CaptureInfo{Timestamp: u.At, Length: n, CaptureLength: n}, frame.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// bothCalls returns a run.json that Decode takes, of call's two calls. The
// second is that of wholeRun again, from ua-c to ua-d through relay-2.
func bothCalls(t *testing.T, call runjson.Run) []byte {
	t.Helper()
	r, err := runjson.Decode(bytes.NewReader(wholeRun(t, call)))
	if err != nil {
		t.Fatal(err)
	}
	second := map[runjson.Name]runjson.Name{"ua-a": "ua-c", "ua-b": "ua-d"}
	for _, ua := range r.UAs {
		ua.Name = second[ua.Name]
		r.UAs = append(r.UAs, ua)
	}
	for i, ua := range r.UAs {
		for _, c := range call.UAs {
			if c.Name == ua.Name {
				r.UAs[i].Argv = append(slices.Clone(ua.Argv), c.Argv...)
			}
		}
	}
	other := r.Relays[0]
	other.Name = "relay-2"
	r.Relays = append(r.Relays, other)
	for i, q := range call.NGRequests {
		r.NGRequests[i].Relay = q.Relay
	}
	id := r.Resolved.CallIDs[0]
	r.Resolved.RelayPorts = slices.Clone(call.Resolved.RelayPorts)
	for i := range r.Resolved.RelayPorts {
		r.Resolved.RelayPorts[i].CallID = id
	}
	for _, d := range r.Directions {
		d.From, d.To = second[d.From], second[d.To]
		for _, c := range call.Directions {
			if e := &d.Loss.EndToEnd; c.From == d.From && c.To == d.To {
				e.Denominator, e.Lost = c.Loss.EndToEnd.Denominator, c.Loss.EndToEnd.Lost
				e.Sender, e.Receiver = &runjson.Side{Packets: e.Denominator}, &runjson.Side{Packets: e.Denominator - e.Lost}
			}
		}
		r.Directions = append(r.Directions, d)
	}
	var b bytes.Buffer
	if err := r.Encode(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// writeF01 writes the files of the run of f01.sh that ended() describes.
func writeF01(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	k := ended()
	for _, d := range []string{"calls/capture", "summary"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writePcap(t, filepath.Join(dir, "calls/capture/bridge.pcap"), k.UDPs)
	files := map[string]any{
		"claim-a.json": map[string]any{"metadata": map[string]string{"uid": "ca"}, "status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []map[string]string{{"device": "b1", "pool": "w"}}}}}},
		"claim-b.json": map[string]any{"metadata": map[string]string{"uid": "cb"}, "status": map[string]any{"allocation": map[string]any{"devices": map[string]any{"results": []map[string]string{{"device": "b2", "pool": "w"}}}}}},
		"relayepochs-after.json": v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{
			{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "cb"}}, {Spec: v1alpha1.RelayEpochSpec{ClaimUID: "ca"}, Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{EndReason: "RelayEnded"}}}}},
		"blockquarantines.json": json.RawMessage(`{"kind":"List","items":[]}`),
	}
	if err := os.WriteFile(filepath.Join(dir, "calls/run.json"), bothCalls(t, k.Calls), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, v := range files {
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var log, watch bytes.Buffer
	for _, e := range k.Record {
		b, _ := json.Marshal(e)
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	for _, p := range k.Pods {
		b, _ := json.Marshal(map[string]any{"type": "MODIFIED", "object": p})
		watch.Write(append(b, '\n'))
	}
	for name, s := range map[string]string{"marks.tsv": "kill\t1020.0\nkilled\t1020.1\n", "processes-a.txt": "relay 10\nrtpengine 11\n",
		"summary/node-w.log": log.String(), "pods-watch.json": watch.String(), "watch-whole": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestF01(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, dir string)
		want   []runjson.JudgmentResult
	}{
		{name: "relay-a killed", change: func(*testing.T, string) {}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "two RTPengines", change: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte("relay 10\nrtpengine 11\nrtpengine 12\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds", "holds", "holds"}},
		{name: "one RTPengine listed twice", change: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte("relay 10\nrtpengine 11\nrtpengine 11\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "last event of the watch cut", change: func(t *testing.T, dir string) {
			file := filepath.Join(dir, "pods-watch.json")
			info, err := os.Stat(file)
			if err == nil {
				err = os.Truncate(file, info.Size()-9)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "void", "holds"}},
		{name: "watch cut", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "watch-whole")); err != nil {
				t.Fatal(err)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "void", "holds"}},
		{name: "relay-b's block moved, then a broken event", change: func(t *testing.T, dir string) {
			file := filepath.Join(dir, "summary", "node-w.log")
			log, err := os.ReadFile(file)
			moved, merr := json.Marshal(state("b2", 23, "Starting", "Cleaning"))
			if err == nil && merr == nil {
				err = os.WriteFile(file, slices.Concat(log, []byte(events.Prefix), moved, []byte("\n"+events.Prefix+"{\n")), 0o644)
			}
			if err != nil || merr != nil {
				t.Fatal(err, merr)
			}
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "fail", "holds", "holds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeF01(t)
			tt.change(t, dir)
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("F01() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// What fails a run does so also when the kill came after the calls, or
// when the capture is cut and so gives no NG requests.
func TestF01Verdict(t *testing.T) {
	cut := func(k *Killed) { k.Calls.NGRequests, k.Calls.Smoke[0].OK = nil, false }
	late := func(k *Killed) { k.Marks = map[string]time.Time{"kill": at(45), "killed": at(45.1)} }
	direct := func(k *Killed) {
		k.Calls.Smoke = append(k.Calls.Smoke, runjson.SmokeCheck{Name: "ua-c's call rtp no direct path", Error: "5 datagrams between 10.0.0.4 and 10.0.0.5"})
	}
	for _, tt := range []struct {
		name    string
		changes []func(*Killed)
		want    runjson.VerdictValue
	}{
		{"nothing wrong", nil, "PASS"},
		{"cut", []func(*Killed){cut}, "INVALID"},
		{"cut, two RTPengines", []func(*Killed){cut, func(k *Killed) { k.RTPengines = 2 }}, "FAIL"},
		{"cut, media went on", []func(*Killed){cut, func(k *Killed) { k.UDPs = append(k.UDPs, fromRelay("ua-b", 20.7)) }}, "FAIL"},
		{"cut, ua-c's media past the relay", []func(*Killed){cut, direct}, "FAIL"},
		{"cut, relay-a restarted", []func(*Killed){cut, func(k *Killed) { k.Pods[1].Status.ContainerStatuses[0].RestartCount = 1 }}, "FAIL"},
		{"cut, relay-a's block not cleaned", []func(*Killed){cut, func(k *Killed) { k.Record = k.Record[:2] }}, "FAIL"},
		{"late kill", []func(*Killed){late}, "INVALID"},
		{"late kill, two RTPengines", []func(*Killed){late, func(k *Killed) { k.RTPengines = 2 }}, "FAIL"},
		{"late kill, ua-c's media past the relay", []func(*Killed){late, direct}, "FAIL"},
	} {
		k := ended()
		for _, change := range tt.changes {
			change(&k)
		}
		r := g1.VariantRun{Observations: k.judge()}
		if r.Judge(); r.Verdict.Value != tt.want {
			t.Errorf("%s: verdict %s %q, want %s", tt.name, r.Verdict.Value, r.Verdict.Reasons, tt.want)
		}
	}
}

// Calls that cannot be read void a run, and what other files show still
// fails it.
func TestF01UnreadCalls(t *testing.T) {
	for _, tt := range []struct {
		name  string
		spoil func(run []byte) []byte
	}{
		{"no run.json", func([]byte) []byte { return nil }},
		{"no lost count", func(run []byte) []byte { return regexp.MustCompile(`"lost": \d+,`).ReplaceAll(run, nil) }},
	} {
		for _, processes := range []string{"rtpengine 7\n", "rtpengine 7\nrtpengine 8\n"} {
			dir := writeF01(t)
			file := filepath.Join(dir, "calls/run.json")
			run, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if b := tt.spoil(run); b != nil {
				if err := os.WriteFile(file, b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte(processes), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := runjson.VerdictValue("INVALID")
			if strings.Count(processes, "\n") > 1 {
				want = "FAIL"
			}
			r := g1.VariantRun{Observations: obs}
			if r.Judge(); r.Verdict.Value != want {
				t.Errorf("%s, processes %q: verdict %s %q, want %s", tt.name, processes, r.Verdict.Value, r.Verdict.Reasons, want)
			}
		}
	}
}

// A file that cannot be read voids what is judged from it, and a fault
// that another file shows still fails the run.
func TestF01UnreadFile(t *testing.T) {
	twoRTPengines := func(t *testing.T, dir string) {
		if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte("rtpengine 11\nrtpengine 12\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	threeRTPengines := func(t *testing.T, dir string) {
		if err := os.WriteFile(filepath.Join(dir, "processes-a.txt"), []byte("rtpengine 11\nrtpengine 12\nrtpengine 13\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	otherBlock := func(t *testing.T, dir string) {
		b, err := json.Marshal(state("b2", 21, "Serving", "Quarantined"))
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(dir, "summary/node-w.log"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := fmt.Fprintf(f, "%s%s\n", events.Prefix, b); err != nil {
			t.Fatal(err)
		}
	}
	// The next two have their fault before what the cut takes away.
	lateRTP := func(t *testing.T, dir string) {
		writePcap(t, filepath.Join(dir, "calls/capture/bridge.pcap"), append(ended().UDPs, fromRelay("ua-b", 20.7), fromRelay("ua-b", 20.8)))
	}
	secondPod := func(t *testing.T, dir string) {
		var watch []byte
		for _, p := range append(ended().Pods, relayA("p2", corev1.PodPending, nil), relayA("p2", corev1.PodRunning, nil)) {
			b, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": p})
			if err != nil {
				t.Fatal(err)
			}
			watch = append(append(watch, b...), '\n')
		}
		if err := os.WriteFile(filepath.Join(dir, "pods-watch.json"), watch, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lostPacket := func(t *testing.T, dir string) {
		k := ended()
		k.Calls.Directions[3].Loss.EndToEnd.Lost = 1
		if err := os.WriteFile(filepath.Join(dir, "calls/run.json"), bothCalls(t, k.Calls), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	marks := []string{"f01-precondition", "f01-kill", "f01-media-stopped", "f01-other-call", "f01-relay-end", "f01-block-end"}
	processes := []string{"f01-precondition", "f01-one-rtpengine"}
	cut := func(b []byte) []byte { return b[:len(b)-2] }
	empty := func([]byte) []byte { return []byte{} }
	for _, tt := range []struct {
		file  string
		spoil func([]byte) []byte // nil takes the file away
		void  []string
		fault func(t *testing.T, dir string)
	}{
		{"marks.tsv", nil, marks, twoRTPengines},
		{"marks.tsv", cut, marks, otherBlock},
		{"marks.tsv", empty, marks, twoRTPengines},
		{"processes-a.txt", nil, processes, otherBlock},
		{"processes-a.txt", cut, processes, otherBlock},
		{"processes-a.txt", empty, processes, otherBlock},
		{"processes-a.txt", cut, processes, threeRTPengines},
		{"calls/capture/bridge.pcap", nil, []string{"f01-media-stopped"}, twoRTPengines},
		{"calls/capture/bridge.pcap", cut, []string{"f01-media-stopped"}, lateRTP},
		{"claim-a.json", nil, []string{"f01-block-end"}, otherBlock},
		{"claim-b.json", nil, []string{"f01-other-call"}, twoRTPengines},
		{"summary/node-w.log", nil, []string{"f01-other-call", "f01-block-end"}, lostPacket},
		{"pods-watch.json", nil, []string{"f01-relay-end"}, otherBlock},
		{"pods-watch.json", cut, []string{"f01-relay-end"}, secondPod},
		{"relayepochs-after.json", nil, []string{"f01-block-end"}, otherBlock},
		{"blockquarantines.json", nil, []string{"f01-block-end"}, otherBlock},
		{"blockquarantines.json", cut, []string{"f01-block-end"}, otherBlock},
		{"blockquarantines.json", func([]byte) []byte { return []byte("{}") }, []string{"f01-block-end"}, otherBlock},
	} {
		t.Run(tt.file, func(t *testing.T) {
			for _, faulty := range []bool{false, true} {
				dir := writeF01(t)
				want := "INVALID"
				if faulty {
					tt.fault(t, dir)
					want = "FAIL"
				}
				file := filepath.Join(dir, tt.file)
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if tt.spoil == nil {
					err = os.Remove(file)
				} else {
					err = os.WriteFile(file, tt.spoil(b), 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
				obs, err := F01(dir)
				if err != nil {
					t.Fatal(err)
				}
				if got := verdict(obs); got != want {
					t.Errorf("with a fault %t: F01() = %s %v, want %s", faulty, got, obs, want)
				}
				var void []string
				for _, o := range obs {
					if o.Result == "void" {
						void = append(void, o.Kind)
					}
				}
				if !faulty && !slices.Equal(void, tt.void) {
					t.Errorf("void are %v, want %v", void, tt.void)
				}
			}
		})
	}
}

// A run without a kill, whose relay-a runs on, is INVALID, and a fault
// that no kill explains still fails it.
func TestF01NoKill(t *testing.T) {
	for _, marks := range []string{"", "kill\t1020.0\n"} {
		for processes, want := range map[string]string{"relay 10\nrtpengine 11\n": "INVALID", "rtpengine 11\nrtpengine 12\n": "FAIL"} {
			dir := writeF01(t)
			k := ended()
			running, err := json.Marshal(map[string]any{"type": "ADDED", "object": k.Pods[0]})
			if err != nil {
				t.Fatal(err)
			}
			starting, err := json.Marshal(k.Record[1])
			if err != nil {
				t.Fatal(err)
			}
			for name, s := range map[string]string{"marks.tsv": marks, "processes-a.txt": processes, "pods-watch.json": string(running) + "\n",
				"summary/node-w.log": events.Prefix + string(starting) + "\n", "relayepochs-after.json": "{}"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := verdict(obs); got != want {
				t.Errorf("marks %q, processes %q: F01() = %s %v, want %s", marks, processes, got, obs, want)
			}
		}
	}
}

// What was read of relay-a's block's end still fails it.
func TestF01BlockEndUnread(t *testing.T) {
	for _, tt := range []struct {
		name   string
		unread string
		change func(*Killed)
		want   runjson.JudgmentResult
	}{
		{"a move not read", nodeLogFile, func(k *Killed) { k.Record = append(k.Record[:2:2], k.Record[3]) }, "void"},
		{"a wrong move", nodeLogFile, func(k *Killed) { k.Record = append(k.Record[:2:2], state("b1", 21, "Starting", "Available")) }, "fail"},
		{"a wrong move, the killed mark not read", "marks.tsv", func(k *Killed) {
			delete(k.Marks, "killed")
			k.Record = append(k.Record[:2:2], state("b1", 21, "Starting", "Available"))
		}, "fail"},
		{"end reason not read", "relayepochs-after.json", func(k *Killed) { k.EndReason = "" }, "void"},
		{"quarantines of a Serving block not read", "blockquarantines.json", func(k *Killed) {
			k.Record = []events.Event{state("b1", 5, "Starting", "Serving"), state("b1", 21, "Serving", "Quarantined")}
			k.EndReason = "UnplannedEnd"
		}, "void"},
		{"a wrong move without the end reason", "relayepochs-after.json", func(k *Killed) {
			k.EndReason, k.Record = "", append(k.Record[:2:2], state("b1", 21, "Starting", "Available"))
		}, "fail"},
	} {
		k := ended()
		tt.change(&k)
		k.Unread = g1.Unread{tt.unread: fs.ErrNotExist}
		if o := k.Unread.Judge(f01KindFiles, BlockEnd(k))[0]; o.Result != tt.want {
			t.Errorf("%s: %s %q, want %s", tt.name, o.Result, o.Reasons, tt.want)
		}
	}
}
