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

package sipmsg

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func sdp(lines ...string) []byte {
	return []byte(strings.Join(lines, "\r\n") + "\r\n")
}

func TestSDPBasic(t *testing.T) {
	s, err := ParseSDP(sdp(
		"v=0",
		"o=- 1 1 IN IP4 10.77.10.11",
		"s=-",
		"c=IN IP4 10.77.10.11",
		"t=0 0",
		"m=audio 20000 RTP/AVP 0 8 101",
		"a=rtpmap:0 PCMU/8000",
	))
	if err != nil {
		t.Fatal(err)
	}
	if s.ConnAddr != netip.MustParseAddr("10.77.10.11") {
		t.Errorf("ConnAddr = %v", s.ConnAddr)
	}
	a := s.Audio
	if a == nil || a.Port != 20000 || a.Proto != "RTP/AVP" {
		t.Fatalf("Audio = %+v", a)
	}
	if len(a.PayloadTypes) != 3 || a.PayloadTypes[0] != 0 || a.PayloadTypes[1] != 8 || a.PayloadTypes[2] != 101 {
		t.Errorf("PayloadTypes = %v", a.PayloadTypes)
	}
	// RTCP is not assumed to be RTP port plus one.
	if a.RTCPPort != 0 || a.RTCPAddr.IsValid() {
		t.Errorf("RTCP = %d %v, want none", a.RTCPPort, a.RTCPAddr)
	}
}

func TestSDPVersionAndDirection(t *testing.T) {
	// The resume offer of a pjsua call, trimmed.
	s, err := ParseSDP(sdp(
		"v=0",
		"o=- 4005865011 4005865013 IN IP4 10.77.10.21",
		"s=pjmedia",
		"t=0 0",
		"m=audio 4000 RTP/AVP 0 120",
		"c=IN IP4 10.77.10.21",
		"a=rtcp:4001 IN IP4 10.77.10.21",
		"a=sendrecv",
	))
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != 4005865013 || s.Audio.Dir != "sendrecv" {
		t.Errorf("Version %d, Dir %q; want 4005865013, sendrecv", s.Version, s.Audio.Dir)
	}
	for _, tc := range []struct {
		lines []string
		want  string
	}{
		{[]string{"m=audio 4000 RTP/AVP 0", "a=inactive"}, "inactive"},
		{[]string{"a=recvonly", "m=audio 4000 RTP/AVP 0"}, "recvonly"},
		{[]string{"a=recvonly", "m=audio 4000 RTP/AVP 0", "a=sendonly"}, "sendonly"},
		{[]string{"m=audio 4000 RTP/AVP 0"}, "sendrecv"},
		{[]string{"m=video 5000 RTP/AVP 96", "a=inactive", "m=audio 4000 RTP/AVP 0"}, "sendrecv"},
	} {
		s, err := ParseSDP(sdp(append([]string{"v=0", "c=IN IP4 10.77.10.21", "t=0 0"}, tc.lines...)...))
		if err != nil || s.Audio.Dir != tc.want {
			t.Errorf("%q: Dir %q, %v; want %q", tc.lines, s.Audio.Dir, err, tc.want)
		}
	}
	for _, o := range []string{"o=- 1 x IN IP4 10.77.10.21", "o=- 1 1 IN IP4", "o=- 1 18446744073709551616 IN IP4 10.77.10.21"} {
		if _, err := ParseSDP(sdp("v=0", o, "c=IN IP4 10.77.10.21", "t=0 0", "m=audio 4000 RTP/AVP 0")); err == nil {
			t.Errorf("%q: want error", o)
		}
	}
}

func TestSDPRTCPWithAddr(t *testing.T) {
	s, err := ParseSDP(sdp(
		"v=0",
		"c=IN IP4 10.77.10.11",
		"t=0 0",
		"m=audio 20000 RTP/AVP 0",
		"a=rtcp:20001 IN IP4 10.77.10.11",
	))
	if err != nil {
		t.Fatal(err)
	}
	if s.Audio.RTCPPort != 20001 || s.Audio.RTCPAddr != netip.MustParseAddr("10.77.10.11") {
		t.Errorf("RTCP = %d %v", s.Audio.RTCPPort, s.Audio.RTCPAddr)
	}
}

func TestSDPRTCPPortOnly(t *testing.T) {
	s, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0", "m=audio 20000 RTP/AVP 0", "a=rtcp:20005"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Audio.RTCPPort != 20005 || s.Audio.RTCPAddr.IsValid() {
		t.Errorf("RTCP = %d %v", s.Audio.RTCPPort, s.Audio.RTCPAddr)
	}
}

func TestSDPMediaConnOverride(t *testing.T) {
	s, err := ParseSDP(sdp(
		"v=0",
		"c=IN IP4 10.77.10.21",
		"t=0 0",
		"m=audio 20000 RTP/AVP 0",
		"c=IN IP4 10.77.10.11",
	))
	if err != nil {
		t.Fatal(err)
	}
	if s.ConnAddr != netip.MustParseAddr("10.77.10.11") {
		t.Errorf("ConnAddr = %v, want the media-level address", s.ConnAddr)
	}
}

func TestSDPSessionConnWhenMediaHasNone(t *testing.T) {
	s, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.21", "t=0 0", "m=audio 20000 RTP/AVP 0"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ConnAddr != netip.MustParseAddr("10.77.10.21") {
		t.Errorf("ConnAddr = %v", s.ConnAddr)
	}
}

func TestSDPTwoAudio(t *testing.T) {
	_, err := ParseSDP(sdp(
		"v=0", "c=IN IP4 10.77.10.11", "t=0 0",
		"m=audio 20000 RTP/AVP 0",
		"m=audio 20002 RTP/AVP 8",
	))
	if err == nil {
		t.Fatal("want error for two audio m-lines")
	}
}

func TestSDPIPv6(t *testing.T) {
	for _, c := range []string{"c=IN IP6 2001:db8::1", "c=IN IP6 ::1"} {
		if _, err := ParseSDP(sdp("v=0", c, "t=0 0", "m=audio 20000 RTP/AVP 0")); err == nil {
			t.Errorf("%s: want error", c)
		}
	}
	// Media-level IP6 as well.
	if _, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0", "m=audio 20000 RTP/AVP 0", "c=IN IP6 ::1")); err == nil {
		t.Error("media-level IP6: want error")
	}
}

func TestSDPOtherMediaIgnored(t *testing.T) {
	s, err := ParseSDP(sdp(
		"v=0", "c=IN IP4 10.77.10.11", "t=0 0",
		"m=video 30000 RTP/AVP 96",
		"c=IN IP4 10.77.10.99",
		"a=rtcp:30001",
		"m=audio 20000 RTP/AVP 0",
	))
	if err != nil {
		t.Fatal(err)
	}
	if s.ConnAddr != netip.MustParseAddr("10.77.10.11") || s.Audio.RTCPPort != 0 || s.Audio.Port != 20000 {
		t.Errorf("got %+v %+v", s, s.Audio)
	}
}

func TestSDPNoAudio(t *testing.T) {
	s, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Audio != nil {
		t.Errorf("Audio = %+v, want nil", s.Audio)
	}
}

func TestSDPMalformedMedia(t *testing.T) {
	for _, m := range []string{
		"m=audio x RTP/AVP 0",
		"m=audio 70000 RTP/AVP 0",
		"m=audio 20000 RTP/AVP zero",
		"m=audio 20000",
		"m=audio 20000 RTP/AVP 128",
		"m=audio 20000 RTP/AVP 300",
	} {
		if _, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0", m)); err == nil {
			t.Errorf("%q: want error", m)
		}
	}
	if s, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0", "m=audio 20000 RTP/AVP 127")); err != nil || s.Audio.PayloadTypes[0] != 127 {
		t.Errorf("pt 127: %v", err)
	}
}

func TestSDPMalformedAttrs(t *testing.T) {
	for _, a := range []string{"a=rtcp:99999", "a=rtcp:x", "a=rtcp:20001 IN IP4", "a=rtcp:20001 IN IP6 ::1"} {
		if _, err := ParseSDP(sdp("v=0", "c=IN IP4 10.77.10.11", "t=0 0", "m=audio 20000 RTP/AVP 0", a)); err == nil {
			t.Errorf("%q: want error", a)
		}
	}
	if _, err := ParseSDP(sdp("v=0", "t=0 0", "m=audio 20000 RTP/AVP 0")); err == nil {
		t.Error("audio without any c= line: want error")
	}
}

// FuzzParseSDP checks that an audio stream ParseSDP accepts has an IPv4
// connection address and one of the four directions.
func FuzzParseSDP(f *testing.F) {
	f.Add([]byte(sdpBody))
	f.Add(sdp("v=0", "o=- 1 2 IN IP4 10.77.10.11", "c=IN IP4 10.77.10.11", "t=0 0", "a=recvonly",
		"m=video 30000 RTP/AVP 96", "m=audio 20000/2 RTP/AVP 0 8 101", "c=IN IP4 224.2.1.1/127",
		"a=rtcp:20001 IN IP4 10.77.10.11", "a=sendonly"))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := ParseSDP(b)
		if err != nil || s.Audio == nil {
			return
		}
		if !s.ConnAddr.Is4() || !slices.Contains(directions, s.Audio.Dir) {
			t.Errorf("%q: parsed as %+v, audio %+v", b, s, *s.Audio)
		}
	})
}
