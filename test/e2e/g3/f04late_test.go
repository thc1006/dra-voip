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
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// lateSIP is a SIP message of call id at second s that starts with start
// and gives the relay's port, if not 0.
func lateSIP(s float64, id, start string, port int) capture.UDP {
	body := ""
	if port != 0 {
		body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 10.77.0.11\r\ns=-\r\nc=IN IP4 10.77.0.11\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", port)
	}
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort("10.77.0.10:5060"), Dst: netip.MustParseAddrPort("10.77.0.24:5060"),
		Payload: fmt.Appendf(nil, "%s\r\nCall-ID: %s\r\nCSeq: 1 INVITE\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", start, id, len(body), body)}
}

// lateRTP is an RTP packet at second s.
func lateRTP(s float64, src, dst string, ssrc uint32, seq uint16) capture.UDP {
	b := make([]byte, 172)
	b[0] = 0x80
	binary.BigEndian.PutUint16(b[2:], seq)
	binary.BigEndian.PutUint32(b[8:], ssrc)
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: b}
}

// lateLog is a UA's log of n packets of ssrc.
func lateLog(n int, from, to string, ssrc uint32) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%d\t0\t0\tfalse\t%064d\n", at(float64(i)).Format(time.RFC3339Nano), from, to, ssrc, i, i)
	}
	return b.String()
}

// writeF04Late writes a run of f04late.sh. Port 30000 was ua-a's and is
// ua-d's in the second call, from 100 s to 110 s, and port 30002 ua-b's and
// then ua-c's, known from the answer at 103 s. The late packets come each
// second from 98 s to 112 s. The relay sends on those to ua-d's port up to
// 104 s, and one that came later, to ua-c.
func writeF04Late(t *testing.T, edit func(files map[string]string, udps []capture.UDP) []capture.UDP) string {
	t.Helper()
	const relayA, relayB, ok = "10.77.0.11:30000", "10.77.0.11:30002", "SIP/2.0 200 OK"
	udps := []capture.UDP{
		lateSIP(1, "c1", "INVITE sip:b@x SIP/2.0", 30002), lateSIP(1.1, "c1", ok, 30000),
		lateRTP(2, "10.77.0.21:4000", relayA, 0xa, 98), lateRTP(2, "10.77.0.22:4000", relayB, 0xb, 98),
		lateSIP(46, "c1", "BYE sip:b@x SIP/2.0", 0), lateSIP(100, "c2", "INVITE sip:d@x SIP/2.0", 30000),
	}
	for s := 98; s <= 112; s++ {
		udps = append(udps, lateRTP(float64(s), "10.77.0.21:4000", relayA, 0xa, uint16(s)), lateRTP(float64(s), "10.77.0.22:4000", relayB, 0xb, uint16(s)))
		if s >= 100 && s <= 104 || s == 107 {
			udps = append(udps, lateRTP(float64(s)+0.1, relayB, "10.77.0.23:4000", 0xa, uint16(s)))
		}
		switch s {
		case 103:
			udps = append(udps, lateSIP(103.5, "c2", ok, 30002))
		case 104, 105, 106:
			at := float64(s) + 0.5
			udps = append(udps, lateRTP(at, "10.77.0.23:4000", relayB, 0xc, uint16(s)), lateRTP(at, "10.77.0.24:4000", relayA, 0xd, uint16(s)),
				lateRTP(at, relayA, "10.77.0.24:4000", 0xc, uint16(s)), lateRTP(at, relayB, "10.77.0.23:4000", 0xd, uint16(s)))
		case 110:
			udps = append(udps, lateSIP(110.5, "c2", "BYE sip:d@x SIP/2.0", 0))
		}
	}
	claim := `{"metadata":{"uid":"%s"},"status":{"allocation":{"devices":{"results":[{"device":"b1","pool":"worker-a"}]}}}}`
	files := map[string]string{
		"media.txt":                  "heuristic strict\n",
		"claim-1.json":               fmt.Sprintf(claim, "u1"),
		"claim-2.json":               fmt.Sprintf(claim, "u2"),
		"endpointownerships.json":    `{"items":[{"spec":{"blocks":[{"name":"b1","advertisedIP":"10.77.0.11","mediaFirst":30000,"mediaLast":30003}]}}]}`,
		"replay-ua-a.txt":            fmt.Sprintf("sent 98 0 %d\n", at(97.9).UnixNano()),
		"replay-ua-b.txt":            fmt.Sprintf("sent 98 0 %d\n", at(97.9).UnixNano()),
		"first/ua-a/out/rtp-out.tsv": lateLog(2, "10.77.0.21:4000", relayA, 0xa),
		"first/ua-b/out/rtp-out.tsv": lateLog(2, "10.77.0.22:4000", relayB, 0xb),
		"new/ua-c/out/rtp-in.tsv":    lateLog(6, relayB, "10.77.0.23:4000", 0xa) + lateLog(3, relayB, "10.77.0.23:4000", 0xd),
		"new/ua-d/out/rtp-in.tsv":    lateLog(3, relayA, "10.77.0.24:4000", 0xc),
		"new/ua-c/out/exit-status":   "0\n",
		"new/ua-d/out/exit-status":   "0\n",
		"new.exit":                   "0\n",
		"labcap.exit":                "0\n",
		"capture/bridge.json":        `{"Stop": {"Signaled": true, "DropsKnown": true}}`,
	}
	if edit != nil {
		udps = edit(files, udps)
	}
	dir := t.TempDir()
	for name, s := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
	return dir
}

func TestF04Late(t *testing.T) {
	const (
		config = `endpoint learning "heuristic", strict source true`
		ofA    = "11 late packets of ua-a reached port 30000 while the second call held it, and the relay sent on 6; 1 of these had come after the second call's first packet on it; ua-c got 6 and ua-d 0"
		ofB    = "7 late packets of ua-b reached port 30002 while the second call held it, and the relay sent on 0; 0 of these had come after the second call's first packet on it; ua-c got 0 and ua-d 0"
	)
	set := func(name, s string) func(map[string]string, []capture.UDP) []capture.UDP {
		return func(files map[string]string, udps []capture.UDP) []capture.UDP {
			files[name] = s
			return udps
		}
	}
	for _, tc := range []struct {
		name string
		edit func(files map[string]string, udps []capture.UDP) []capture.UDP
		void string // "" for a record that holds
		has  []string
	}{
		{name: "whole", has: []string{config, `the second call exited with "0"`, ofA, ofB, "of each other's media ua-c got 3 packets and ua-d 3"}},
		{name: "delayed", edit: set("media.txt", "delayed\n"), has: []string{`endpoint learning "delayed", strict source false`, ofA}},
		{name: "one claim", edit: set("claim-2.json", `{"metadata":{"uid":"u1"},"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}`), void: "not two claims one block"},
		{name: "another block", edit: set("claim-2.json", `{"metadata":{"uid":"u2"},"status":{"allocation":{"devices":{"results":[{"device":"b2"}]}}}}`), void: "not two claims one block"},
		{name: "ua-b's log lost", edit: set("first/ua-b/out/rtp-out.tsv", ""), void: "ua-b: the first call: rtp-out.tsv: no packets", has: []string{ofA}},
		{name: "nothing sent again", edit: set("replay-ua-a.txt", ""), void: "ua-a: replay-ua-a.txt: no packet sent", has: []string{ofB}},
		{name: "ua-c's log cut", edit: set("new/ua-c/out/rtp-in.tsv", "x"), void: "rtp-in.tsv"},
		{name: "ua-c's log empty", edit: set("new/ua-c/out/rtp-in.tsv", ""), void: "new/ua-c/out/rtp-in.tsv: no packets", has: []string{ofB}},
		{name: "ua-d's log empty", edit: set("new/ua-d/out/rtp-in.tsv", ""), void: "new/ua-d/out/rtp-in.tsv: no packets", has: []string{ofA, ofB}},
		{name: "ua-d's log with an empty line only", edit: set("new/ua-d/out/rtp-in.tsv", "\n"), void: "new/ua-d/out/rtp-in.tsv: no packets", has: []string{ofA, ofB}},
		{name: "ua-c did not end", edit: func(files map[string]string, udps []capture.UDP) []capture.UDP {
			delete(files, "new/ua-c/out/exit-status")
			return udps
		}, void: "exit-status", has: []string{ofA, ofB}},
		{name: "the second call broke", edit: set("new.exit", "1\n"), has: []string{`the second call exited with "1"`, ofA, ofB}},
		{name: "the second call's end not kept", edit: func(files map[string]string, udps []capture.UDP) []capture.UDP {
			delete(files, "new.exit")
			return udps
		}, void: "new.exit"},
		{name: "no BYE of the second call", edit: func(_ map[string]string, udps []capture.UDP) []capture.UDP {
			return slices.DeleteFunc(udps, func(u capture.UDP) bool { return u.At.Equal(at(110.5)) })
		}, void: "no BYE of the second call"},
		{name: "an empty new.exit", edit: set("new.exit", ""), void: "new.exit is empty", has: []string{ofA, ofB}},
		{name: "an empty exit-status", edit: set("new/ua-c/out/exit-status", ""), void: "new/ua-c/out/exit-status is empty", has: []string{ofA, ofB}},
		{name: "no media settings", edit: set("media.txt", ""), void: "media.txt is empty", has: []string{ofA, ofB}},
		{name: "labcap failed", edit: set("labcap.exit", "1\n"), void: "labcap's exit status", has: []string{ofA}},
		{name: "packets dropped", edit: set("capture/bridge.json", `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 500}}`), void: "kernel drops 500", has: []string{ofA}},
		{name: "late packets end early", edit: func(_ map[string]string, udps []capture.UDP) []capture.UDP { return udps[:len(udps)-4] }, void: "not all through the second call"},
		{name: "late packets begin late", edit: set("replay-ua-a.txt", fmt.Sprintf("sent 98 0 %d\n", at(101.5).UnixNano())), void: "not all through the second call", has: []string{ofB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := F04(writeF04Late(t, tc.edit))
			if err != nil || len(obs) != 1 {
				t.Fatalf("F04() = %+v, %v; want one observation", obs, err)
			}
			var got []string
			for _, r := range obs[0].Reasons {
				got = append(got, string(r))
			}
			all := strings.Join(got, "\n")
			if (obs[0].Result == "void") != (tc.void != "") || obs[0].Result == "fail" || !strings.Contains(all, tc.void) {
				t.Errorf("F04() = %s, want void for %q\n%s", obs[0].Result, tc.void, all)
			}
			for _, want := range tc.has {
				if !strings.Contains(all, want) {
					t.Errorf("no %q in\n%s", want, all)
				}
			}
		})
	}
}
