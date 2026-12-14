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
	"fmt"
	"net/netip"
	"time"
)

// The jitter of G0b's robustness runs (design 8.1): a delay uniform in
// NetemDelay ± NetemJitter, as netem gives without a distribution.
const (
	NetemDelay  = 150 * time.Millisecond
	NetemJitter = 140 * time.Millisecond
)

// NetemAdd are the tc commands that delay, on tap, the UDP from src to dst
// at port and port+1, RTP and RTCP, and nothing else: an htb root whose
// unclassified packets go out at once, and netem under its class 1:2.
// The htb root replaces the noqueue root libvirt puts on each tap, which
// tc qdisc add would not.
func NetemAdd(tap string, src, dst netip.Addr, port uint16) [][]string {
	return [][]string{
		{"tc", "qdisc", "replace", "dev", tap, "root", "handle", "1:", "htb"},
		{"tc", "class", "add", "dev", tap, "parent", "1:", "classid", "1:2", "htb", "rate", "1gbit"},
		{"tc", "qdisc", "add", "dev", tap, "parent", "1:2", "handle", "20:", "netem", "limit", "1000",
			"delay", fmt.Sprintf("%dms", NetemDelay.Milliseconds()), fmt.Sprintf("%dms", NetemJitter.Milliseconds())},
		{"tc", "filter", "add", "dev", tap, "parent", "1:", "protocol", "ip", "prio", "1", "u32",
			"match", "ip", "src", src.String() + "/32", "match", "ip", "dst", dst.String() + "/32",
			"match", "ip", "dport", fmt.Sprint(port), "0xfffe", "flowid", "1:2"},
	}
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
