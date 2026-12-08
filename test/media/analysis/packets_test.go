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

package analysis_test

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

func TestSDPs(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 1, 0, time.UTC)
	msg := func(addr string, port, rtcp uint16) judge.SDPMsg {
		return judge.SDPMsg{At: at, SDP: sipmsg.SDP{ConnAddr: netip.MustParseAddr(addr),
			Audio: &sipmsg.Media{Port: port, Proto: "RTP/AVP", PayloadTypes: []uint8{0, 101}, RTCPPort: rtcp}}}
	}
	c := judge.CallSDPs{Offer: msg("10.77.10.21", 4000, 4001), RelayOffer: msg("10.77.10.11", 20170, 20171),
		RelayAnswer: msg("10.77.10.11", 20144, 20145), Answer: msg("10.77.10.22", 4000, 0)}
	c.Answer.Audio = nil
	got := analysis.SDPs(c)
	want := []analysis.SDP{
		{Role: "offer", At: at, Addr: "10.77.10.21", Port: 4000, RTCPPort: 4001, PayloadTypes: []uint8{0, 101}},
		{Role: "relay-offer", At: at, Addr: "10.77.10.11", Port: 20170, RTCPPort: 20171, PayloadTypes: []uint8{0, 101}},
		{Role: "relay-answer", At: at, Addr: "10.77.10.11", Port: 20144, RTCPPort: 20145, PayloadTypes: []uint8{0, 101}},
		{Role: "answer", At: at, Addr: "10.77.10.22"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SDPs = %+v, want %+v", got, want)
	}
}

func TestPacketsRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 5, 123456789, time.UTC)
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	vs := []judge.PacketVerdict{
		{SSRC: 0x2b66cca6, Seq: 7, Timestamp: 1120, At: at, Up: at.Add(-time.Millisecond), Verdict: judge.Clear},
		{SSRC: 0x2b66cca6, Seq: 8, Timestamp: 1280, At: at.Add(20 * time.Millisecond), Verdict: judge.Uncertain},
	}
	want := append(analysis.Packets(d, "arrival", vs), analysis.Packets(d, "delivery", vs[1:])...)
	if want[0].Column != "arrival" || want[2].Column != "delivery" || want[2].Direction != d || want[1].Seq != 8 {
		t.Fatalf("Packets = %+v", want)
	}
	dir := t.TempDir()
	if err := analysis.WritePackets(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := analysis.ReadPackets(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
	b, _ := os.ReadFile(filepath.Join(dir, analysis.PacketsFile))
	if n := strings.Count(string(b), "\n"); n != 3 || !strings.Contains(string(b), `"verdict":"uncertain"`) {
		t.Errorf("%d lines, want one JSON object per packet:\n%s", n, b)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"an unknown key", `"seq":7`, `"seq":7,"extra":1`},
		{"a missing key", `"timestamp":1120,`, ``},
		{"spaced", `"seq":7`, `"seq": 7`},
		{"a blank line", "\n", "\n\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, analysis.PacketsFile), []byte(strings.Replace(string(b), tc.from, tc.to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := analysis.ReadPackets(dir); err == nil {
			t.Errorf("%s: read without error", tc.name)
		}
	}
}

// TestAnalysisRecords writes T1's first sample, the 4a assertions, the
// RTCP legs and the parse counts with the rest.
func TestAnalysisRecords(t *testing.T) {
	a := sample()
	a.Directions[0].FirstSample = &analysis.FirstSample{Pos: 248, RMs: 31.25, XMs: 1.5}
	a.Directions[0].Mix = &analysis.Mix{Lo: 40000, Hi: 40160, NoneBefore: true, After: true, PeerBefore: true, PeerAfter: false}
	a.SDPs = []analysis.SDP{{Role: "offer", Addr: "10.77.10.21", Port: 4000, PayloadTypes: []uint8{0}}}
	a.RTCP = []analysis.RTCPLeg{{Point: "bridge", Src: "10.77.10.21:4001", Dst: "10.77.10.11:20145", Count: 4,
		CNAMEs: []string{"0123456789abcdef"}, LongestIntervalMs: 5120}}
	a.Parse = []judge.Parse{{Path: "capture/bridge.pcap", Unreassembled: 2}}
	dir := t.TempDir()
	if err := analysis.Write(dir, a); err != nil {
		t.Fatal(err)
	}
	got, err := analysis.Read(dir)
	if err != nil || !reflect.DeepEqual(got, a) {
		t.Errorf("read back %+v, %v, want %+v", got, err, a)
	}
	b, _ := os.ReadFile(filepath.Join(dir, analysis.File))
	for _, key := range []string{`"rMs": 31.25`, `"holds": false`, `"longestIntervalMs": 5120`, `"unreassembled": 2`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("%s has no %s", analysis.File, key)
		}
	}
	rec := judge.RTCPLeg{Src: netip.MustParseAddrPort("10.77.10.21:4001"), Dst: netip.MustParseAddrPort("10.77.10.11:20145"),
		Count: 4, CNAMEs: []string{"0123456789abcdef"}, LongestInterval: 5120 * time.Millisecond}
	if got := analysis.RTCPLegs("bridge", []judge.RTCPLeg{rec}); !reflect.DeepEqual(got, a.RTCP) {
		t.Errorf("RTCPLegs = %+v, want %+v", got, a.RTCP)
	}
	m := judge.Mix{Lo: 40000, Hi: 40160, NoneBefore: true, After: true, PeerBefore: true}
	if got := analysis.MixOf(m); *got != *a.Directions[0].Mix {
		t.Errorf("MixOf = %+v, want %+v", *got, *a.Directions[0].Mix)
	}
}
