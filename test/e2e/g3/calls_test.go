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
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// writeTwoCalls writes a run to dir in which ua-a's call c1 through relay-1
// and ua-c's c2 through relay-2 are answered at start and end with their
// BYEs, in seconds since the epoch or 0 for none, after edits of its run.json, verdict
// and topology. Its NG requests, in run.json and the capture, are these
// calls' and the delete of a call beside them at each relay, 35 s after start.
func writeTwoCalls(t *testing.T, dir string, start int64, byes [2]int64, edit func(*runjson.Run, *lab.FinalVerdict, *topology.Topology)) {
	t.Helper()
	old := analyzeCalls
	analyzeCalls = func(_ string, _ topology.Topology, c, other g0a.Call) []g0a.Check {
		return []g0a.Check{{Name: "sip caller user"}, {Name: c.Caller + " crosstalk"}, {Name: other.Caller + " crosstalk", Err: errors.New("not this call's")}}
	}
	t.Cleanup(func() { analyzeCalls = old })
	top := topology.G0b()
	top.Sets = map[string]int{"ua-a": 1, "ua-c": 2}
	r := runjson.Run{CaseID: "crosstalk", RunID: "20261227T100000Z-a1b2", Outcome: &runjson.Outcome{Holds: true},
		CaptureHealth: []runjson.CaptureHealth{wholeBridge(time.Unix(byes[0], 0))}}
	v := lab.FinalVerdict{Schema: lab.VerdictSchema, RunID: string(r.RunID), OK: true}
	for _, p := range lab.VerdictParts {
		v.Parts = append(v.Parts, lab.VerdictPart{Name: p, OK: true})
	}
	kam := netip.AddrPortFrom(top.Kamailio.IP, top.SIPPort)
	var udps []capture.UDP
	for i, uas := range [][2]string{{"ua-a", "ua-b"}, {"ua-c", "ua-d"}} {
		id, relay := fmt.Sprintf("c%d", i+1), runjson.NGRequest{Relay: fmt.Sprintf("relay-%d", i+1)}
		var addrs [2]netip.AddrPort
		for j, name := range uas {
			ua, err := top.UA(name)
			if err != nil {
				t.Fatal(err)
			}
			addrs[j] = netip.AddrPortFrom(ua.IP, top.SIPPort)
			d := replacement().Call.Directions[j]
			d.CallID, d.From, d.To = id, runjson.Name(name), runjson.Name(uas[1-j])
			r.Directions = append(r.Directions, d)
		}
		send := func(at int64, src, dst netip.AddrPort, first, cseq string) {
			udps = append(udps, capture.UDP{At: time.Unix(at, 0), Src: src, Dst: dst, Payload: fmt.Appendf(nil,
				"%s\r\nFrom: <sip:%s@x>;tag=f\r\nTo: <sip:%s@x>;tag=t\r\nCall-ID: %s\r\nCSeq: %s\r\nContent-Length: 0\r\n\r\n", first, uas[0], uas[1], id, cseq)})
		}
		send(start, addrs[0], kam, "INVITE sip:x@x SIP/2.0", "1 INVITE")
		send(start, kam, addrs[0], "SIP/2.0 200 OK", "1 INVITE")
		relay.At, relay.Command = time.Unix(start, 0), "answer"
		r.NGRequests = append(r.NGRequests, relay)
		if byes[i] == 0 {
			continue
		}
		send(byes[i], addrs[0], kam, "BYE sip:x@x SIP/2.0", "2 BYE")
		relay.At, relay.Command = time.Unix(byes[i]+1, 0), "delete"
		r.NGRequests = append(r.NGRequests, relay)
	}
	if edit != nil {
		edit(&r, &v, &top)
	}
	ng := func(n runjson.NGRequest, id string) {
		for _, relay := range topology.G0b().Relays {
			if relay.Name == n.Relay {
				udps = append(udps, capture.UDP{At: n.At, Src: netip.AddrPortFrom(top.Kamailio.IP, 40000), Dst: netip.AddrPortFrom(relay.IP, relay.NGPort),
					Payload: fmt.Appendf(nil, "1_1 d7:call-id%d:%s7:command%d:%se", len(id), id, len(n.Command), n.Command)})
			}
		}
	}
	for _, n := range r.NGRequests {
		ng(n, strings.Replace(n.Relay, "relay-", "c", 1))
	}
	for _, relay := range []string{"relay-1", "relay-2"} {
		other := runjson.NGRequest{At: time.Unix(start+35, 0), Relay: relay, Command: "delete"}
		r.NGRequests = append(r.NGRequests, other)
		ng(other, "other")
	}
	files := map[string]string{}
	for name, x := range map[string]any{"run.json": r, "lab/verdict.json": v, "topology.json": top} {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Join(dir, name)] = string(b)
	}
	labfake.WriteFiles(t, files)
	if err := os.MkdirAll(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
}

// failPart makes the part of v fail with reason.
func failPart(v *lab.FinalVerdict, part, reason string) {
	v.OK = false
	for i, p := range v.Parts {
		if p.Name == part {
			v.Parts[i] = lab.VerdictPart{Name: part, Reasons: []string{reason}}
		}
	}
}

// Each call of a run gets its own NG requests, its directions, its BYE and
// the run's errors, but not the other call's wait for its BYE.
func TestTwoCalls(t *testing.T) {
	const wait = "%s:5060 got no 200 for the BYE: not within 3m30s"
	a, c := fmt.Sprintf(wait, "10.77.0.21"), fmt.Sprintf(wait, "10.77.0.23")
	for _, tc := range []struct {
		name string
		edit func(*runjson.Run, *lab.FinalVerdict, *topology.Topology)
		want [2]string // the failed checks of each call
	}{
		{"both ran", nil, [2]string{}},
		{"one BYE without a 200", func(_ *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) {
			failPart(v, "smoke", "execution/call: "+c)
		}, [2]string{"", "run: execution/call: " + c}},
		{"no BYE with a 200", func(_ *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) {
			failPart(v, "smoke", "execution/call: "+a+"\n"+c)
		}, [2]string{"run: execution/call: " + a, "run: execution/call: " + c}},
		{"another error of the call", func(_ *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) {
			failPart(v, "smoke", "execution/call: "+a+"\nua-d exited 1, want 0")
		}, [2]string{"run: execution/call: " + a + "; ua-d exited 1, want 0", "run: execution/call: ua-d exited 1, want 0"}},
		{"the lab's clocks", func(_ *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) {
			failPart(v, "clock", "ua-1: x")
		}, [2]string{"lab clock: not judged", "lab clock: not judged"}},
	} {
		dir := t.TempDir()
		writeTwoCalls(t, dir, 1000, [2]int64{1180, 1190}, tc.edit)
		var run runjson.Run
		if err := readJSON(filepath.Join(dir, "run.json"), &run); err != nil {
			t.Fatal(err)
		}
		calls, err := twoCalls(dir, run, 180*time.Second)
		if err != nil || len(calls) != 2 {
			t.Errorf("%s: twoCalls() = %d calls, %v; want 2", tc.name, len(calls), err)
			continue
		}
		for i, call := range calls {
			var failed []string
			for _, s := range call.Smoke {
				if !s.OK {
					failed = append(failed, s.Name+": "+s.Error)
				}
			}
			if own := []string{"ua-a", "ua-c"}[i] + " crosstalk"; !slices.ContainsFunc(call.Smoke, func(s runjson.SmokeCheck) bool { return s.Name == own }) {
				t.Errorf("%s: call %d has no check %q: %+v", tc.name, i, own, call.Smoke)
			}
			relay, deletes := relayDeletes(call)
			if got := strings.Join(failed, ", "); got != tc.want[i] || call.Resolved.CallIDs[0] != fmt.Sprintf("c%d", i+1) || len(call.Directions) != 2 ||
				firstBYE(call).Unix() != []int64{1180, 1190}[i] || relay != fmt.Sprintf("relay-%d", i+1) || len(call.NGRequests) != 2 || len(deletes) != 1 {
				t.Errorf("%s: call %d is %q at %q, BYE %v, %d directions, NG %+v, failed %q; want its own, failed %q",
					tc.name, i, call.Resolved.CallIDs[0], relay, firstBYE(call), len(call.Directions), call.NGRequests, got, tc.want[i])
			}
		}
	}
}

// A call without a BYE does not get the one of the other call.
func TestTwoCallsNoBYE(t *testing.T) {
	dir := t.TempDir()
	writeTwoCalls(t, dir, 1000, [2]int64{1180, 0}, nil)
	var run runjson.Run
	if err := readJSON(filepath.Join(dir, "run.json"), &run); err != nil {
		t.Fatal(err)
	}
	calls, err := twoCalls(dir, run, 180*time.Second)
	if err != nil || len(calls) != 2 || firstBYE(calls[0]).Unix() != 1180 || !firstBYE(calls[1]).IsZero() {
		t.Errorf("twoCalls() = %+v, %v; want a BYE at 1180 s in the first call alone", calls, err)
	}
}

// A tone of the other call in a UA's recording fails that UA's call alone.
func TestCallChecksCrosstalk(t *testing.T) {
	dir, f := t.TempDir(), tone.Frequencies
	for ua, peer := range map[string]float64{"ua-a": f[1], "ua-b": f[0], "ua-c": f[3], "ua-d": f[2]} {
		s := tone.Sine(peer, g0a.ToneAmplitude, 0, 8000, 3*8000)
		if ua == "ua-a" {
			for i, v := range tone.Sine(f[3], g0a.ToneAmplitude/10, 0, 8000, len(s)) {
				s[i] += v
			}
		}
		if err := os.MkdirAll(filepath.Join(dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := wav.Write(filepath.Join(dir, ua, "out", "rec.wav"), 8000, s); err != nil {
			t.Fatal(err)
		}
	}
	first, second := g0a.Call{Caller: "ua-a", Callee: "ua-b"}, g0a.Call{Caller: "ua-c", Callee: "ua-d"}
	for _, tc := range []struct {
		call, other g0a.Call
		want        string
	}{{first, second, "ua-a crosstalk false, ua-b crosstalk true"}, {second, first, "ua-c crosstalk true, ua-d crosstalk true"}} {
		var got []string
		for _, c := range callChecks(dir, topology.G0b(), tc.call, tc.other) {
			if strings.HasSuffix(c.Name, " crosstalk") {
				got = append(got, fmt.Sprintf("%s %t", c.Name, c.Err == nil))
			}
		}
		if s := strings.Join(got, ", "); s != tc.want {
			t.Errorf("crosstalk checks of %s's call: %s; want %s", tc.call.Caller, s, tc.want)
		}
	}
}

// Calls on one relay, another run's verdict, or a file that is cut or
// missing are an error.
func TestTwoCallsUnread(t *testing.T) {
	type edit = func(*runjson.Run, *lab.FinalVerdict, *topology.Topology)
	unread := func(name string, e edit, spoil func(dir string) error) {
		dir := t.TempDir()
		writeTwoCalls(t, dir, 1000, [2]int64{1180, 1190}, e)
		if err := spoil(dir); err != nil {
			t.Fatal(err)
		}
		var run runjson.Run
		if err := readJSON(filepath.Join(dir, "run.json"), &run); err != nil {
			t.Fatal(err)
		}
		if _, err := twoCalls(dir, run, 180*time.Second); err == nil {
			t.Errorf("%s: twoCalls() gave no error", name)
		}
	}
	whole := func(string) error { return nil }
	unread("one relay", func(_ *runjson.Run, _ *lab.FinalVerdict, top *topology.Topology) { top.Sets["ua-c"] = 1 }, whole)
	unread("another run's verdict", func(_ *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) { v.RunID = "20261227T100000Z-ffff" }, whole)
	unread("an NG request cut", nil, func(dir string) error {
		pcap := filepath.Join(dir, "capture", "bridge.pcap")
		udps, _, err := capture.ReadUDP(pcap)
		i := slices.IndexFunc(udps, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("7:command")) })
		if err != nil || i < 0 {
			return fmt.Errorf("no NG request in the capture: %v", err)
		}
		udps[i].Payload = udps[i].Payload[:20]
		pcaptest.WriteUDP(t, pcap, udps)
		return nil
	})
	for _, file := range []string{"topology.json", "lab/verdict.json", "capture/bridge.pcap"} {
		unread(file+" cut", nil, func(dir string) error { return os.Truncate(filepath.Join(dir, file), 10) })
		unread(file+" missing", nil, func(dir string) error { return os.Remove(filepath.Join(dir, file)) })
	}
}
