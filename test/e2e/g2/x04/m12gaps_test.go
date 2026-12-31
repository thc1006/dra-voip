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
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// relayed is a packet of a call: when its UA sent it and when the relay did.
type relayed struct {
	up, down time.Time
	seq      uint16
}

// steady is a packet each 20 ms from from to to, in seconds.
func steady(from, to float64) (ps []relayed) {
	for i := range int((to - from) / 0.02) {
		up := at(from + 0.02*float64(i))
		ps = append(ps, relayed{up, up.Add(time.Millisecond), uint16(i)})
	}
	return ps
}

// tardy has the relay send what the UA sent from from to to only at to.
func tardy(ps []relayed, from, to float64) []relayed {
	ps = slices.Clone(ps)
	for i := range ps {
		if ps[i].up.After(at(from)) && ps[i].up.Before(at(to)) {
			ps[i].down = at(to)
		}
	}
	return ps
}

// paused leaves out what the UA would have sent from from to to.
func paused(ps []relayed, from, to float64) []relayed {
	ps = slices.DeleteFunc(slices.Clone(ps), func(p relayed) bool { return p.up.After(at(from)) && p.up.Before(at(to)) })
	for i := range ps {
		ps[i].seq = uint16(i)
	}
	return ps
}

// gapsCall is call c, answered at 10.5 s, with the packets of ua-a and
// ua-b, and its UAs' files, by clocks that are behind the capture's.
func gapsCall(fromA, fromB []relayed, behind time.Duration) (udps []capture.UDP, files map[string]string) {
	udps, files = invite(10.5, 1, "sendrecv", callCPort), map[string]string{}
	for i, u := range udps {
		udps[i].Payload = []byte(strings.Replace(string(u.Payload), "call-a", "call-c", 1))
	}
	for i, ps := range [][]relayed{fromA, fromB} {
		hop := [][3]string{{"10.77.0.21:4100", "10.77.0.11:20002", "10.77.0.22:4100"}, {"10.77.0.22:4100", "10.77.0.11:20000", "10.77.0.21:4100"}}[i]
		var out, in strings.Builder
		for _, p := range ps {
			line := func(at time.Time, src, dst string) string {
				return fmt.Sprintf("%s\t%s\t%s\t7\t%d\t%d\t0\tfalse\t%064d\n", at.Add(-behind).Format(time.RFC3339Nano), src, dst, p.seq, 160*int(p.seq), 0)
			}
			up, down := udp(0, hop[0], hop[1]), udp(0, hop[1], hop[2])
			up.At, down.At = p.up, p.down
			up.Payload = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16([]byte{0x80, 0}, p.seq), 160*uint32(p.seq)), 7)
			down.Payload = up.Payload
			udps = append(udps, up, down)
			out.WriteString(line(p.up, hop[0], hop[1]))
			in.WriteString(line(p.down.Add(time.Millisecond), hop[1], hop[2]))
		}
		sides := []string{"c-caller", "c-callee"}
		files[filepath.Join("ua", sides[i], "rtp-out.tsv")] = out.String()
		files[filepath.Join("ua", sides[1-i], "rtp-in.tsv")] = in.String()
		files[filepath.Join("ua", sides[i], "exit-status")] = "0\n"
	}
	files[filepath.Join("ua", "c-caller", "sip.log")] = at(9).Add(-behind).Format(time.RFC3339Nano) + " recv SIP/2.0 100 Trying (1 INVITE)\n" +
		at(10.5).Add(-behind).Format(time.RFC3339Nano) + " recv SIP/2.0 200 OK (1 INVITE)\n"
	return udps, files
}

// The call ends with ua-a's BYE at 20 s. JudgeM12's last row judges it.
func TestCallGaps(t *testing.T) {
	t.Parallel()
	bye := sipAt(20, "10.77.0.21:5060", "10.77.0.10:5060", "BYE sip:ua-b@10.77.0.22 SIP/2.0", "2 BYE", ";tag=t", "")
	bye.Payload = []byte(strings.Replace(string(bye.Payload), "call-a", "call-c", 1))
	clocks := func(ahead float64) string {
		var b strings.Builder
		for _, ip := range []string{"10.78.0.21", "10.78.0.22", "10.78.0.21", "10.78.0.22"} {
			fmt.Fprintf(&b, "%s %d %d %d\n", ip, at(5).UnixNano(), at(5+ahead).UnixNano(), at(5).UnixNano())
		}
		return b.String()
	}
	const pcap = "capture/bridge.pcap"
	lost := map[string]string{"labcap.exit": "1\n"}
	a := steady(10.6, 20)
	_, whole := gapsCall(a, a, 0)
	const inA = "ua/c-caller/rtp-in.tsv"
	told := invite(14.9, 2, "sendrecv", callCPort) // and ua-b gets another direction
	told[1].Payload = []byte(strings.Replace(string(told[1].Payload), "sendrecv", "inactive", 1))
	for i, u := range told {
		told[i].Payload = []byte(strings.Replace(string(u.Payload), "call-a", "call-c", 1))
	}
	if o := callGaps(t.TempDir(), ""); !first(o, "m12-c-gaps", "void "+noCall) {
		t.Errorf("callGaps() without a Call-ID = %+v", o)
	}
	for _, tc := range []struct {
		name         string
		fromA, fromB []relayed
		lacks        string // what the capture lacks of the BYE and the 200
		more         []capture.UDP
		behind       time.Duration
		files        map[string]string // in place of the run's; removed when empty
		want, beside string            // the first reason, and what the others have
	}{
		{"no gap", a, a, "", nil, 0, nil, "holds", ""},
		{"the relay was late to ua-b", tardy(a, 15, 15.5), a, "", nil, 0, nil, "fail ua-a to ua-b: in the bridge capture, no packet for", ""},
		{"the relay was late to ua-a", a, tardy(a, 15, 15.5), "", nil, 0, nil, "fail ua-b to ua-a: in the bridge capture, no packet for", ""},
		{"300 ms are allowed", a, tardy(a, 15, 15.3), "", nil, 0, nil, "holds", ""},
		{"late in the first second", tardy(a, 10.7, 11.4), a, "", nil, 0, nil, "holds", ""},
		{"ua-b paused", a, paused(a, 15, 15.5), "", nil, 0, nil, "void ua-b to ua-a: in the bridge capture, no packet for", "but ua-b sent the relay no packet"},
		{"ua-b paused, told so by Kamailio alone", a, paused(a, 15, 15.5), "", told, 0, nil, "fail ua-b to ua-a: in the bridge capture, no packet for", "asked ua-b to send nothing"},
		{"a capture with holes", a, a, "", nil, 0, lost, "void labcap's exit status", ""},
		{"late, a capture with holes", a, tardy(a, 15, 15.5), "", nil, 0, lost, "fail ua-b to ua-a: no packet for", "labcap's exit status"},
		{"no capture", a, a, "", nil, 0, map[string]string{pcap: ""}, "void open ./capture/bridge.pcap", "the relay's address is not known"},
		{"late, no capture", a, tardy(a, 15, 15.5), "", nil, 0, map[string]string{pcap: ""}, "fail ua-b to ua-a: no packet for", "open ./capture/bridge.pcap"},
		{"no BYE, and ua-b stopped first", a, steady(10.6, 18), "BYE", nil, 0, nil, "void the bridge capture lacks call c's BYE", ""},
		{"no BYE, and late", a, tardy(a, 15, 15.5), "BYE", nil, 0, nil, "fail ua-b to ua-a: in the bridge capture, no packet for", "lacks call c's BYE"},
		{"a log that is missing", a, a, "", nil, 0, map[string]string{"ua/c-caller/rtp-in.tsv": ""}, "void ua-b to ua-a: open ./ua/c-caller/rtp-in.tsv", ""},
		{"late, and that log is missing", a, tardy(a, 15, 15.5), "", nil, 0, map[string]string{"ua/c-caller/rtp-in.tsv": ""}, "fail ua-b to ua-a: in the bridge capture", "open ./ua/c-caller/rtp-in.tsv"},
		{"no answer known", a, a, "", nil, 0, map[string]string{pcap: "", "ua/c-caller/sip.log": ""}, "void open ./capture/bridge.pcap", "no time of call c is known in which ua-b hears ua-a"},
		{"no clocks.txt", a, a, "", nil, 0, map[string]string{"clocks.txt": ""}, "void clocks.txt does not show", ""},
		{"late, no clocks.txt", a, tardy(a, 15, 15.5), "", nil, 0, map[string]string{"clocks.txt": ""}, "fail ua-b to ua-a", "clocks.txt does not show"},
		{"late after the first second, no capture", a, tardy(a, 11.4, 12), "", nil, 0, map[string]string{pcap: ""}, "fail ua-b to ua-a: no packet for", ""},
		{"late to the end, no capture", a, tardy(a, 19.6, 20), "", nil, 0, map[string]string{pcap: ""}, "fail ua-b to ua-a: no packet for", ""},
		{"clocks 0.4 s apart, late after the first second", a, tardy(a, 11.4, 11.9), "", nil, 0, map[string]string{"clocks.txt": clocks(0.4)}, "fail ua-b to ua-a: in the bridge capture, no packet for", ""},
		{"clocks 5 s apart", a, a, "", nil, 0, map[string]string{"clocks.txt": clocks(5)}, "void no time of call c is known", ""},
		{"the UAs' clocks 0.4 s behind", a, a, "", nil, 400 * time.Millisecond, map[string]string{"clocks.txt": clocks(-0.4)}, "holds", ""},
		{"clocks 0.4 s apart, late in the last 0.4 s", a, tardy(a, 19.65, 20), "", nil, 0, map[string]string{"clocks.txt": clocks(0.4)}, "fail ua-b to ua-a: in the bridge capture, no packet for", ""},
		{"clocks 0.4 s apart, ua-b paused in the last 0.6 s", a, paused(a, 19.4, 19.95), "", nil, 0, map[string]string{"clocks.txt": clocks(0.4)}, "void ua-b to ua-a: in the bridge capture, no packet for", "but ua-b sent the relay no packet"},
		{"and ua-a logged more than the capture has", a, paused(a, 19.4, 19.95), "", nil, 0, map[string]string{"clocks.txt": clocks(0.4), inA: whole[inA]}, "void ua-b to ua-a: in the bridge capture, no packet for", "but the UA logged packets there that the capture lacks"},
		{"clocks 0.4 s ahead, late in the first second", a, tardy(a, 10.7, 11.45), "", nil, -400 * time.Millisecond, map[string]string{"clocks.txt": clocks(0.4)}, "holds", ""},
		{"clocks 0.4 s behind, no 200, late in the first second", a, tardy(a, 10.95, 11.45), "200", nil, 400 * time.Millisecond, map[string]string{"clocks.txt": clocks(-0.4)}, "void the bridge capture lacks the 200", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			udps, files := gapsCall(tc.fromA, tc.fromB, tc.behind)
			if udps = append(append(udps, bye), tc.more...); tc.lacks != "" {
				udps = slices.DeleteFunc(udps, func(u capture.UDP) bool {
					return strings.Contains(strings.SplitN(string(u.Payload), "\r\n", 2)[0], tc.lacks)
				})
			}
			slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
			maps.Copy(files, map[string]string{"labcap.exit": "0\n", "capture/bridge.json": tapRecord(at(5), at(30), cleanStop), "clocks.txt": clocks(0)})
			for name, content := range files {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
			}
			pcaptest.WriteUDP(t, filepath.Join(dir, pcap), udps)
			for name, content := range tc.files {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
				if content == "" {
					if err := os.Remove(filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			obs, err := JudgeM12(dir)
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[len(obs)-1]; !first(o, "m12-c-gaps", tc.want) || !strings.Contains(fmt.Sprint(o.Reasons), tc.beside) {
				t.Errorf("JudgeM12()'s last row = %+v; want %q with %q", o, tc.want, tc.beside)
			}
			if rs := obs[len(obs)-1].Reasons; len(slices.Compact(slices.Sorted(slices.Values(rs)))) != len(rs) {
				t.Errorf("a reason comes twice in %q", rs)
			}
		})
	}
}
