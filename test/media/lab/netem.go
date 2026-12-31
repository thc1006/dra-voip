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
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// Netem is the jitter of a G0b robustness run: a delay uniform in
// DelayMs ± JitterMs, as netem gives without a distribution.
type Netem struct {
	DelayMs  int64 `json:"delayMs"`
	JitterMs int64 `json:"jitterMs"`
}

// DefaultNetem is the netem of the robustness series.
var DefaultNetem = Netem{DelayMs: 150, JitterMs: 140}

// StressJitterMs is the most jitter under which the robustness series
// judges a call (#3310). Over it, a run is a stress run: the receiver's
// jitter buffer conceals so many markers that a call made invalid by its
// pre-injection placement is expected, not a failure.
const StressJitterMs = 70

// Stress reports whether a run under n is a stress run.
func (n Netem) Stress() bool { return n.JitterMs > StressJitterMs }

// Hold is the longest n delays a datagram.
func (n Netem) Hold() time.Duration {
	return time.Duration(n.DelayMs+n.JitterMs) * time.Millisecond
}

// CaptureTail is how long a capture goes on at least after the last
// datagram, in a netem's calibration and after a call of g0run.
const CaptureTail = time.Second

// netemMaxHoldMs is half of CaptureTail.
const netemMaxHoldMs = int64(CaptureTail / 2 / time.Millisecond)

// Check says why no run can measure under n.
func (n Netem) Check() error {
	switch {
	case n.DelayMs < 0 || n.JitterMs < 0:
		return fmt.Errorf("netem delay %d ms or jitter %d ms is negative", n.DelayMs, n.JitterMs)
	case n.DelayMs == 0:
		return errors.New("netem delay 0 ms: a calibration could not tell it from no netem")
	case n.JitterMs > n.DelayMs:
		return fmt.Errorf("netem jitter %d ms is over the delay %d ms", n.JitterMs, n.DelayMs)
	case n.DelayMs > netemMaxHoldMs-n.JitterMs:
		return fmt.Errorf("netem delay %d ms and jitter %d ms hold a datagram over %d ms", n.DelayMs, n.JitterMs, netemMaxHoldMs)
	}
	return nil
}

// NetemAdd are the tc commands that delay by n, on tap, the UDP from src,
// or from anywhere if src is not valid, to dst at port and port+1, RTP and
// RTCP, and nothing else: an htb root
// whose unclassified packets go out at once, and netem under its class
// 1:2. The htb root replaces the noqueue root libvirt puts on each tap,
// which tc qdisc add would not.
func NetemAdd(tap string, src, dst netip.Addr, port uint16, n Netem) [][]string {
	return [][]string{
		{"tc", "qdisc", "replace", "dev", tap, "root", "handle", "1:", "htb"},
		{"tc", "class", "add", "dev", tap, "parent", "1:", "classid", "1:2", "htb", "rate", "1gbit"},
		{"tc", "qdisc", "add", "dev", tap, "parent", "1:2", "handle", "20:", "netem", "limit", "1000",
			"delay", fmt.Sprintf("%dms", n.DelayMs), fmt.Sprintf("%dms", n.JitterMs)},
		NetemFilter(tap, src, dst, port, RTPMask),
	}
}

// Masks of NetemFilter: RTPMask takes a UA's RTP and RTCP ports. NATMask,
// with a port of the NAT's Rewrite, takes ports 32768 to 49151, which hold
// all of Rewrite's and no UA's own.
const RTPMask, NATMask uint16 = 0xfffe, 0xc000

// NetemFilter is the tc command that has NetemAdd's netem on tap delay the
// UDP from src, or from anywhere if src is not valid, to the ports of dst
// that are port under mask. u32 reads the port at its offset whatever the
// protocol, so the filter matches UDP, 17, too.
func NetemFilter(tap string, src, dst netip.Addr, port, mask uint16) []string {
	match := []string{"match", "ip", "dst", dst.String() + "/32", "match", "ip", "protocol", "17", "0xff",
		"match", "ip", "dport", fmt.Sprint(port), fmt.Sprintf("%#x", mask)}
	if src.IsValid() {
		match = append([]string{"match", "ip", "src", src.String() + "/32"}, match...)
	}
	return slices.Concat([]string{"tc", "filter", "add", "dev", tap, "parent", "1:", "protocol", "ip", "prio", "1", "u32"}, match,
		[]string{"flowid", "1:2"})
}

// NetemReads read tap's qdiscs and filters, with their statistics, as
// JSON.
func NetemReads(tap string) [][]string {
	return [][]string{
		{"tc", "-s", "-j", "qdisc", "show", "dev", tap},
		{"tc", "-s", "-j", "filter", "show", "dev", tap},
	}
}

// NetemDel removes what NetemAdd put on tap and puts back libvirt's
// noqueue root; tc qdisc del would leave the host's default qdisc.
func NetemDel(tap string) []string {
	return []string{"tc", "qdisc", "replace", "dev", tap, "root", "handle", "0:", "noqueue"}
}
