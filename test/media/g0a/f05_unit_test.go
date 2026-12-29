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
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestRunItemF05(t *testing.T) {
	a, _ := topology.G0a().UA("ua-a")
	for _, tc := range []struct {
		variant string
		kind    runjson.InjectionKind
		args    string
	}{
		{variant: "replay", kind: "replayed-srtp", args: " injector replay -pcap /capture/bridge.pcap -from 10.77.10.21:4000 -to 10.77.10.11:20000 -first 150 -count 50"},
		{variant: "wrong-key", kind: "wrong-key-srtp", args: fmt.Sprintf(" injector forge -wrong-key -from 10.77.10.21:4000 -to 10.77.10.11:20000 -ssrc 4660 -seq 500 -ts 80000 -duration 1s -freq %v", tone.Frequencies[a.Tone])},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			f := m01Host(t).on("run --rm --pull=never --name dravoip-g0a-injector ", fixed("sent 7 160 1764806405000000000\nsent 8 320 1764806405020000000\n", nil)).
				on("exec dravoip-g0a-relay-1 ngquery ", fixed("d6:result2:oke", nil))
			d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
			p := newPcapFile(t)
			p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.21", 4000)))
			// ua-a's last RTP to relay-1 has SSRC 4660, sequence number 500
			// and timestamp 80000; relay-1's RTP to ua-b and ua-b's later RTP
			// to relay-1 are not ua-a's.
			p.udp(netip.MustParseAddrPort("10.77.10.21:4000"), netip.MustParseAddrPort("10.77.10.11:20000"),
				[]byte{0x80, 0, 0x01, 0xf4, 0, 0x01, 0x38, 0x80, 0, 0, 0x12, 0x34, 0xff, 0xff})
			p.udp(netip.MustParseAddrPort("10.77.10.11:20002"), netip.MustParseAddrPort("10.77.10.22:4000"),
				[]byte{0x80, 0, 0x02, 0, 0, 0x02, 0, 0, 0, 0, 0x56, 0x78, 0xff, 0xff})
			p.udp(netip.MustParseAddrPort("10.77.10.22:4000"), netip.MustParseAddrPort("10.77.10.11:20002"),
				[]byte{0x80, 0, 0x03, 0, 0, 0x03, 0, 0, 0, 0, 0x9a, 0xbc, 0xff, 0xff})
			captures(&d, p)
			dir, bins := runDir(t), testBins
			tools := t.TempDir()
			bins.Injector, bins.Ngquery = filepath.Join(tools, "injector"), filepath.Join(tools, "ngquery")
			writeFile(t, tools, "injector", "static binary")
			writeFile(t, tools, "ngquery", "static binary")
			s, err := runItem(t.Context(), d, dir, "r1", m01, bins, "F05", tc.variant, 0)
			if err != nil {
				t.Fatal(err)
			}
			c := f.calls()
			callsInOrder(t, c, run("ua-b "), run("ua-a "), "connected", "sleep 5s", "run --rm --pull=never --name dravoip-g0a-injector ",
				"sleep 3s", "exec dravoip-g0a-relay-1 ngquery -ng 10.77.10.11:25001 -call-id c1", "call ended")
			argvHas(t, c, run("ua-a "), "pjsua-wrapper /out --use-srtp=2 --srtp-secure=0 --srtp-suite=AES_CM_128_HMAC_SHA1_80 --null-audio ")
			argvHas(t, c, run("ua-b "), "pjsua-wrapper /out --use-srtp=2 --srtp-secure=0 --srtp-suite=AES_CM_128_HMAC_SHA1_80 --null-audio ")
			argvHas(t, c, "run --rm --pull=never --name dravoip-g0a-injector ", "--cap-add NET_RAW ",
				"-v "+filepath.Join(dir, "capture")+":/capture:ro ", tc.args)
			if in := s.Call.Injections; len(in) != 1 || !in[0].Observed || string(in[0].ID) != tc.variant || in[0].Kind != tc.kind {
				t.Errorf("injections %+v, want %s observed, of kind %s", in, tc.variant, tc.kind)
			}
			want := `"replace-origin recrypt SDES-only-AES_CM_128_HMAC_SHA1_80"`
			if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg")); err != nil || !strings.Contains(string(b), want) {
				t.Errorf("g0-variant.cfg %q, %v; want %s", b, err, want)
			}
			if b, err := os.ReadFile(filepath.Join(dir, QueryFile("ua-a"))); string(b) != "d6:result2:oke" {
				t.Errorf("%s: %q, %v; want the relay's reply", QueryFile("ua-a"), b, err)
			}
		})
	}
	if _, err := runItem(t.Context(), deps{}, runDir(t), "r1", m01, testBins, "F05", "other", 0); err == nil {
		t.Error("F05 ran variant other")
	}
}
