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

package faults

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// rule is the lab injection of match, as g0a.NFT.InjectHold loads it.
func rule(match string) string {
	return `add rule bridge dravoip_lab pre ` + match + ` counter drop comment "dravoip:fault"`
}

func TestSIPMatch(t *testing.T) {
	b := netip.MustParseAddrPort("10.77.0.22:5060")
	for _, tc := range []struct{ start, want string }{
		{start: "BYE ", want: `iifname "lm-cp" ip daddr 10.77.0.22 udp dport 5060 @th,64,32 0x42594520`},
		{start: "SIP/2.0 200 OK\r\n", want: `iifname "lm-cp" ip daddr 10.77.0.22 udp dport 5060 @th,64,128 0x5349502f322e3020323030204f4b0d0a`},
	} {
		m, err := SIPMatch("lm-cp", b, tc.start)
		if err != nil || m != tc.want {
			t.Errorf("SIPMatch(%q) = %q, %v; want %q", tc.start, m, err, tc.want)
		}
		if err := lab.LintInjection(rule(m)); err != nil {
			t.Errorf("SIPMatch(%q): %v", tc.start, err)
		}
	}
	for _, start := range []string{"", "SIP/2.0 200 OK\r\nV"} {
		if m, err := SIPMatch("lm-cp", b, start); err == nil || !strings.Contains(err.Error(), "not 1 to 16 bytes") {
			t.Errorf("SIPMatch(%q) = %q, %v; want an error of not 1 to 16 bytes", start, m, err)
		}
	}
}

func TestMediaMatch(t *testing.T) {
	sdp := func(lines ...string) sipmsg.SDP {
		t.Helper()
		s, err := sipmsg.ParseSDP([]byte("v=0\r\nc=IN IP4 10.77.0.22\r\nm=audio 4000 RTP/AVP 0\r\n" + strings.Join(lines, "")))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := `iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`
	for name, s := range map[string]sipmsg.SDP{
		"no a=rtcp":   sdp(),
		"a=rtcp":      sdp("a=rtcp:4001\r\n"),
		"its address": sdp("a=rtcp:4001 IN IP4 10.77.0.22\r\n"),
	} {
		m, err := MediaMatch("lm-ua-2", s)
		if err != nil || m != want {
			t.Errorf("%s: MediaMatch = %q, %v; want %q", name, m, err, want)
		}
		if err := lab.LintInjection(rule(m)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	last := sdp()
	last.Audio.Port = 65535
	for _, tc := range []struct {
		name string
		s    sipmsg.SDP
		want string
	}{
		{name: "no audio", s: sipmsg.SDP{ConnAddr: netip.MustParseAddr("10.77.0.22")}, want: "no audio stream"},
		{name: "RTCP apart", s: sdp("a=rtcp:4003\r\n"), want: "does not follow"},
		{name: "RTCP elsewhere", s: sdp("a=rtcp:4001 IN IP4 10.77.0.24\r\n"), want: "does not follow"},
		{name: "last port", s: last, want: "does not follow"},
	} {
		if m, err := MediaMatch("lm-ua-2", tc.s); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: MediaMatch = %q, %v; want an error with %q", tc.name, m, err, tc.want)
		}
	}
}
