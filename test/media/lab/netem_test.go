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

package lab

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/nat"
)

func TestNetemAdd(t *testing.T) {
	n := Netem{DelayMs: 60, JitterMs: 20}
	src, dst := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.22")
	got := strings.Join(NetemAdd("lm-ua-2", src, dst, 4000, n)[2], " ")
	if want := "tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay 60ms 20ms"; got != want {
		t.Errorf("NetemAdd(%+v) adds %q, want %q", n, got, want)
	}
	if got, want := n.Hold(), 80*time.Millisecond; got != want {
		t.Errorf("%+v.Hold() = %v, want %v", n, got, want)
	}
}

// Without a source the filter takes what any host sends to the UA's port.
func TestNetemAddAnySource(t *testing.T) {
	dst := netip.MustParseAddr("10.77.0.22")
	got := strings.Join(NetemAdd("lm-ua-2", netip.Addr{}, dst, 4000, Netem{DelayMs: 150, JitterMs: 70})[3], " ")
	want := "tc filter add dev lm-ua-2 parent 1: protocol ip prio 1 u32 match ip dst 10.77.0.22/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"
	if got != want {
		t.Errorf("filter %q, want %q", got, want)
	}
	// The root allowlist takes it, on the media network and the UAs' port only.
	for f, ok := range map[string]bool{want: true, strings.Replace(want, "10.77.0.22/32", "10.78.0.22/32", 1): false,
		strings.Replace(want, "dport 4000", "dport 5060", 1): false, strings.Replace(want, "10.77.0.22/32", "10.77.0.0/24", 1): false} {
		if got := netemCall(strings.Fields(f)); got != ok {
			t.Errorf("netemCall(%q) = %t, want %t", f, got, ok)
		}
	}
}

// NATMask takes every port a NAT rewrites to, and no UA's RTP port.
func TestNATMask(t *testing.T) {
	const port = nat.RewriteMin & NATMask
	if nat.RewriteMax&NATMask != port || uaRTPPort&NATMask == port {
		t.Errorf("mask %#x: ports %d to %d and %d; want the first two alike and the last not", NATMask, nat.RewriteMin, nat.RewriteMax, uaRTPPort)
	}
}

func TestNetemCheck(t *testing.T) {
	for _, tc := range []struct {
		n   Netem
		why string
	}{
		{DefaultNetem, ""},
		{Netem{DelayMs: 1}, ""},
		{Netem{}, "delay 0 ms"},
		{Netem{DelayMs: 60}, ""},
		{Netem{DelayMs: 250, JitterMs: 250}, ""},
		{Netem{DelayMs: -1}, "is negative"},
		{Netem{DelayMs: 10, JitterMs: -1}, "is negative"},
		{Netem{DelayMs: 20, JitterMs: 21}, "jitter 21 ms is over the delay 20 ms"},
		{Netem{DelayMs: 251, JitterMs: 250}, "hold a datagram over 500 ms"},
		{Netem{DelayMs: 1 << 62, JitterMs: 1 << 62}, "hold a datagram over 500 ms"},
	} {
		err := tc.n.Check()
		if (err == nil) != (tc.why == "") || err != nil && !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%+v.Check() = %v, want %q", tc.n, err, tc.why)
		}
	}
}

// The root allowlist takes NetemAdd's netem only as NetemAdd writes one
// that Check passes.
func TestNetemCallNetem(t *testing.T) {
	for _, tc := range []struct {
		delay, jitter string
		want          bool
	}{
		{"60ms", "20ms", true},
		{"1ms", "0ms", true},
		{"0ms", "0ms", false},
		{"250ms", "250ms", true},
		{"251ms", "250ms", false},
		{"20ms", "21ms", false},
		{"-1ms", "0ms", false},
		{"060ms", "20ms", false},
		{"60ms", "20msx", false},
		{"60", "20ms", false},
		{"60s", "20ms", false},
	} {
		a := strings.Fields("tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay " + tc.delay + " " + tc.jitter)
		if got := netemCall(a); got != tc.want {
			t.Errorf("netemCall with delay %s %s = %t, want %t", tc.delay, tc.jitter, got, tc.want)
		}
	}
}
