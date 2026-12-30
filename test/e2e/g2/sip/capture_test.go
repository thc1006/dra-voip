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

package sip

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestCaptureJudges(t *testing.T) {
	// G0b's call from ua-a to ua-b; its judgments read no pjsua output.
	udps, _, err := capture.ReadUDP(filepath.Join("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	top := topology.G0b()
	relay, err := top.Relay(top.Sets["ua-a"])
	if err != nil {
		t.Fatal(err)
	}
	d := judge.Direction{CallID: "m01", From: "ua-a", To: "ua-b"}
	// The point names the evidence; CheckSIP's own is bridge.
	js, legs, err := CaptureJudges(udps, "uas", top, d, 20*time.Second, relay)
	if got := results(js); err != nil || got != "sdp holds, sdp holds, packets holds" ||
		slices.ContainsFunc(js, func(j judge.Judgment) bool { return !slices.Contains(j.Evidence, "uas") }) {
		t.Fatalf("the call: got %s, error %v; want each to hold, from uas", got, err)
	}
	// ua-a sends one packet straight to ua-b's RTP port.
	direct := udps[len(udps)-1]
	direct.Src, direct.Dst = legs.Caller.RTP, legs.Callee.RTP
	js, _, err = CaptureJudges(append(udps, direct), "bridge", top, d, 20*time.Second, relay)
	if got := results(js); err != nil || got != "sdp holds, sdp holds, packets fail" {
		t.Errorf("a UA to UA datagram: got %s, error %v", got, err)
	}
	if _, _, err := CaptureJudges(udps[:1], "bridge", top, d, 20*time.Second, relay); err == nil {
		t.Error("one datagram: got no error")
	}
	for _, dur := range []time.Duration{m06Length, 76232920489 * time.Nanosecond} {
		if _, _, err := CaptureJudges(udps, "bridge", top, d, dur, relay); err != nil {
			t.Errorf("a call of %v: got error %v", dur, err)
		}
	}
	a, aerr := top.UA("ua-a")
	b, berr := top.UA("ua-b")
	if err := errors.Join(aerr, berr); err != nil {
		t.Fatal(err)
	}
	sip := func(ip netip.Addr) netip.AddrPort { return netip.AddrPortFrom(ip, top.SIPPort) }
	kam := sip(top.Kamailio.IP)
	// Without the caller's INVITE, CheckSIP finds no SDP of the call.
	for _, c := range []struct {
		name     string
		src, dst netip.AddrPort
		start    string
	}{
		{"the INVITE to ua-b", kam, sip(b.IP), "INVITE "},
		{"ua-b's 200", sip(b.IP), kam, "SIP/2.0 200"},
		{"the 200 to ua-a", kam, sip(a.IP), "SIP/2.0 200"},
	} {
		lost := slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool {
			p := string(u.Payload)
			return u.Src == c.src && u.Dst == c.dst && strings.HasPrefix(p, c.start) && strings.Contains(p, " INVITE\r\n")
		})
		if _, _, err := CaptureJudges(lost, "bridge", top, d, 20*time.Second, relay); err == nil || len(lost) == len(udps) {
			t.Errorf("without %s: got error %v from %d of %d datagrams", c.name, err, len(lost), len(udps))
		}
	}
}

func results(js []judge.Judgment) string {
	var s string
	for i, j := range js {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("%s %s", j.Kind, j.Result)
	}
	return s
}
