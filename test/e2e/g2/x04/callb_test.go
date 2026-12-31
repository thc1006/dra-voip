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

package x04

import (
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// beforeC are the files of a run that stopped before relay C.
var beforeC = map[string]string{"claims.json": `{"a": "ua", "b": "ub"}`,
	"watch-relayepochs.json": `{"type": "ADDED", "object": {"spec": {"block": "b1", "claimUID": "ua", "epoch": "ea"}}}
{"type": "ADDED", "object": {"spec": {"block": "b2", "claimUID": "ub", "epoch": "eb"}}}
`}

// TestCallB has call b from 14 s to 41 s, row 7 at 20 s and row 20 at 40 s.
func TestCallB(t *testing.T) {
	t.Parallel()
	const uaC, uaD, up, down = "10.77.0.23:4000", "10.77.0.24:4000", "10.77.0.11:20004", "10.77.0.11:20006"
	// leg is RTP every 20 ms from src to dst.
	leg := func(src, dst string, late float64) (out []capture.UDP) {
		for i := range 1350 {
			u := udp(14+0.02*float64(i)+late, src, dst)
			u.Payload = make([]byte, 172)
			u.Payload[0] = 0x80
			binary.BigEndian.PutUint16(u.Payload[2:], uint16(i))
			binary.BigEndian.PutUint32(u.Payload[4:], uint32(160*i))
			out = append(out, u)
		}
		return out
	}
	without := func(udps []capture.UDP, from, to float64) []capture.UDP {
		return slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool { return u.At.After(at(from)) && u.At.Before(at(to)) })
	}
	ofB := func(u capture.UDP) capture.UDP {
		u.Payload = []byte(strings.Replace(string(u.Payload), "call-a", "call-b", 1))
		return u
	}
	const cSIP, dSIP, kamailio, byeC = "10.77.0.23:5060", "10.77.0.24:5060", "10.77.0.10:5060", "BYE sip:ua-c@10.77.0.23 SIP/2.0"
	bye := func(sec float64, src, dst string) capture.UDP {
		return ofB(sipAt(sec, src, dst, byeC, "2 BYE", ";tag=t", ""))
	}
	const sdp = "v=0\r\no=- 1 2 IN IP4 10.77.0.24\r\ns=-\r\nc=IN IP4 10.77.0.24\r\nt=0 0\r\nm=audio 4000 RTP/AVP 0\r\na="
	told := []capture.UDP{ofB(sipAt(29.9, dSIP, kamailio, "SIP/2.0 200 OK", "2 INVITE", ";tag=t", sdp+"sendrecv\r\n")),
		ofB(sipAt(29.91, kamailio, cSIP, "SIP/2.0 200 OK", "2 INVITE", ";tag=t", sdp+"inactive\r\n"))}
	cSent, dGot, dSent, cGot := leg(uaC, up, 0), leg(down, uaD, 0.0002), leg(uaD, down, 0), leg(up, uaC, 0.0002)
	all := slices.Concat(cSent, dGot, dSent, cGot)
	// ua-c pauses as a UA does: it numbers nothing in the time.
	pause := func(udps []capture.UDP) (out []capture.UDP) {
		for i, u := range udps {
			if i >= 800 { // 30 s
				u.At = u.At.Add(time.Second)
			}
			out = append(out, u)
		}
		return out
	}
	row := func(sec float64, name string) string { return at(sec).Format(time.RFC3339Nano) + " " + name + "\n" }
	steps := row(10, "row 2") + row(13, "row 6") + row(20, "row 7") + row(40, "row 20") + row(41.5, "done")
	run := func(udps []capture.UDP, steps, beats string) string {
		files := map[string]string{"steps.txt": steps, "heartbeat.txt": beats,
			filepath.Join("ua", "b-caller", "steps.jsonl"): `{"id": "invite", "callID": "call-b"}` + "\n"}
		if !strings.Contains(steps, "row 20") {
			maps.Copy(files, beforeC)
		}
		return crosstalkRun(t, udps, files)
	}
	judge := func(dir string) (g1.Observation, error) {
		fails, voids := callB(dir, "main")
		return g1.NewObservation("x", fails, voids), nil
	}
	for _, tc := range []struct {
		name, want string
		udps       []capture.UDP
		steps      string
		beats      string
	}{
		{"no gap", "holds", all, steps, beats(0, 0)},
		{"ua-d got nothing for 0.4 s", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 4", slices.Concat(cSent, without(dGot, 30, 30.4), dSent, cGot), steps, beats(0, 0)},
		{"ua-d got nothing from B for 0.4 s, but from ua-c", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 4",
			slices.Concat(cSent, without(dGot, 30, 30.4), without(leg(uaC, uaD, 0), 20, 30), dSent, cGot), steps, beats(0, 0)},
		{"ua-c got nothing at the end", "fail call b, ua-d to ua-c: in the bridge capture, no packet for ", slices.Concat(cSent, dGot, dSent, without(cGot, 39.6, 50)), steps, beats(0, 0)},
		{"before row 7", "holds", slices.Concat(cSent, without(dGot, 17, 18), dSent, cGot), steps, beats(0, 0)},
		{"in a stall", "void call b, ua-c to ua-d: in the bridge capture, no packet for 1", slices.Concat(cSent, without(dGot, 30, 31), dSent, cGot), steps, beats(28, 36)},
		{"across a stall's edge", "void call b, ua-c to ua-d: in the bridge capture, no packet for 5", slices.Concat(cSent, without(dGot, 35.75, 36.25), dSent, cGot), steps, beats(28, 36)},
		{"no beats", "void the calls' audio is not judged", slices.Concat(cSent, without(dGot, 30, 31), dSent, cGot), steps, ""},
		{"in another stall", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 1", slices.Concat(cSent, without(dGot, 37, 38), dSent, cGot), steps, beats(22, 30)},
		{"after the last beat", "void call b, ua-c to ua-d: in the bridge capture, no packet for 4", slices.Concat(cSent, without(dGot, 38, 38.4), dSent, cGot), steps, beats(38, 301)},
		{"ua-c paused", "void call b, ua-c to ua-d: in the bridge capture, no packet for 1.02s from ", slices.Concat(pause(cSent), pause(dGot), dSent, cGot), steps, beats(0, 0)},
		{"ua-c paused, but ua-d did not ask", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 1.02s from ", slices.Concat(told, pause(cSent), pause(dGot), dSent, cGot), steps, beats(0, 0)},
		{"ua-d started late", "void call b, ua-d to ua-c: ua-d sent the relay RTP only from ", slices.Concat(cSent, dGot, without(dSent, 0, 25), without(cGot, 0, 25.001)), steps, beats(0, 0)},
		{"ua-d stopped", "void call b, ua-d to ua-c: ua-d sent the relay RTP only from ", slices.Concat(cSent, dGot, without(dSent, 30, 50), without(cGot, 30.001, 50)), steps, beats(0, 0)},
		{"Kamailio ended the call", "fail Kamailio sent 10.77.0.23:5060 a BYE of call b", append([]capture.UDP{bye(35, kamailio, cSIP)}, all...), steps, beats(0, 0)},
		{"Kamailio ended call a", "holds", append([]capture.UDP{sipAt(35, kamailio, cSIP, byeC, "2 BYE", ";tag=t", "")}, all...), steps, beats(0, 0)},
		{"Kamailio ended the call after row 20", "holds", append([]capture.UDP{bye(40.5, kamailio, cSIP)}, all...), steps, beats(0, 0)},
		{"ua-d ended the call", "holds", append([]capture.UDP{bye(35, dSIP, kamailio), bye(35.1, kamailio, cSIP)}, all...), steps, beats(0, 0)},
		{"stopped after a gap", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 4", slices.Concat(cSent, without(dGot, 30, 30.4), dSent, cGot),
			strings.Replace(steps, "row 20", "row 9", 1), beats(0, 0)},
		{"stopped", "void steps.txt has no row 20", all, strings.Replace(steps, "row 20", "row 9", 1), beats(0, 0)},
		{"no row after row 6", "void steps.txt has no row after row 6", all, strings.Replace(steps, "row 7", "row 8", 1), beats(0, 0)},
		{"no RTP", "void call b, ua-c to ua-d: the bridge capture has no RTP from ua-c", nil, steps, beats(0, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if o, _ := judge(run(tc.udps, tc.steps, tc.beats)); !first(o, "x", tc.want) {
				t.Errorf("callB() = %+v, want %q", o, tc.want)
			}
		})
	}
	// Without the capture's record a gap may be a hole, but what the capture has is no gap.
	lackingFiles(t, func() string { return run(all, steps, beats(0, 0)) }, judge, "capture/bridge.pcap", "steps.txt", "ua/b-caller/steps.jsonl",
		"claims.json", "watch-relayepochs.json", "endpointownerships.json")
	gap := slices.Concat(cSent, without(dGot, 30, 31), dSent, cGot)
	lackingFiles(t, func() string { return run(gap, steps, beats(0, 0)) }, judge, "capture/bridge.json", "labcap.exit")
	ended := append([]capture.UDP{bye(35, kamailio, cSIP)}, all...)
	lackingFiles(t, func() string { return run(ended, steps, beats(0, 0)) }, judge, "capture/bridge.json", "labcap.exit", "ua/b-caller/steps.jsonl")
	noID := run(gap, steps, beats(0, 0))
	if err := os.Remove(filepath.Join(noID, "ua", "b-caller", "steps.jsonl")); err != nil {
		t.Fatal(err)
	}
	if o, _ := judge(noID); !first(o, "x", "fail call b, ua-c to ua-d: in the bridge capture, no packet for 1") {
		t.Errorf("callB() of a gap without the Call-ID = %+v, want fail", o)
	}
	for _, b := range []string{"", beats(28, 36)} {
		if o, _ := judge(run(all, steps, b)); b == "" && o.Result != "void" || b != "" && o.Result != "holds" {
			t.Errorf("callB() of no gap with %d bytes of beats = %+v", len(b), o)
		}
	}
}
