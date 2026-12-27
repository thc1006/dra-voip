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

package nat

import (
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// Flow is a UDP flow through a NAT: Inner sent to Remote, which saw it
// come from Outer. Out counts the datagrams the NAT forwarded from Inner,
// In those to Outer it forwarded to Inner, and Dropped those to Outer it
// did not.
type Flow struct {
	Inner, Outer, Remote netip.AddrPort
	Out, In, Dropped     int
}

// Align pairs inside, a capture of n's Inside, with outside, a capture
// beyond n. A datagram from Inside crossed n when one with the same
// payload left Outside for its destination; one to Outside crossed back
// when one with the same payload reached its flow's Inner from its
// source. It returns the flows, in the order of their first datagram
// outside.
func (n NAT) Align(inside, outside []capture.UDP) []Flow {
	type key struct {
		peer    netip.AddrPort
		payload string
	}
	// The inner ends of the datagrams that left Inside, and of those that
	// reached it, by remote end and payload, oldest first.
	sent, got := map[key][]netip.AddrPort{}, map[key][]netip.AddrPort{}
	for _, u := range inside {
		switch {
		case n.Inside.Contains(u.Src.Addr()):
			k := key{u.Dst, string(u.Payload)}
			sent[k] = append(sent[k], u.Src)
		case n.Inside.Contains(u.Dst.Addr()):
			k := key{u.Src, string(u.Payload)}
			got[k] = append(got[k], u.Dst)
		}
	}
	var flows []Flow
	for _, u := range outside {
		switch {
		case u.Src.Addr() == n.Outside:
			k := key{u.Dst, string(u.Payload)}
			q := sent[k]
			if len(q) == 0 {
				continue
			}
			sent[k] = q[1:]
			i := slices.IndexFunc(flows, func(f Flow) bool { return f.Inner == q[0] && f.Outer == u.Src && f.Remote == u.Dst })
			if i < 0 {
				i = len(flows)
				flows = append(flows, Flow{Inner: q[0], Outer: u.Src, Remote: u.Dst})
			}
			flows[i].Out++
		case u.Dst.Addr() == n.Outside:
			i := slices.IndexFunc(flows, func(f Flow) bool { return f.Outer == u.Dst && f.Remote == u.Src })
			if i < 0 {
				continue
			}
			k := key{u.Src, string(u.Payload)}
			if q := got[k]; len(q) > 0 && q[0] == flows[i].Inner {
				got[k] = q[1:]
				flows[i].In++
			} else {
				flows[i].Dropped++
			}
		}
	}
	return flows
}

// Unpaired returns a flow for each source and destination of outside whose
// datagrams left Outside but are in none of flows: the capture of Inside
// lacks them. Its Inner is addr at the port seen outside, as in mode
// Preserve.
func (n NAT) Unpaired(addr netip.Addr, outside []capture.UDP, flows []Flow) []Flow {
	var lost []Flow
	for _, u := range outside {
		same := func(f Flow) bool { return f.Outer == u.Src && f.Remote == u.Dst }
		if u.Src.Addr() == n.Outside && !slices.ContainsFunc(flows, same) && !slices.ContainsFunc(lost, same) {
			lost = append(lost, Flow{Inner: netip.AddrPortFrom(addr, u.Src.Port()), Outer: u.Src, Remote: u.Dst})
		}
	}
	return lost
}

// Unmap returns outside with each flow's Outer replaced by its Inner, so
// that a check reads the flows as Inner sent and got them.
func Unmap(outside []capture.UDP, flows []Flow) []capture.UDP {
	type ends struct{ outer, remote netip.AddrPort }
	inner := map[ends]netip.AddrPort{}
	for _, f := range flows {
		inner[ends{f.Outer, f.Remote}] = f.Inner
	}
	out := slices.Clone(outside)
	for i, u := range out {
		if a, ok := inner[ends{u.Src, u.Dst}]; ok {
			out[i].Src = a
		} else if a, ok := inner[ends{u.Dst, u.Src}]; ok {
			out[i].Dst = a
		}
	}
	return out
}
