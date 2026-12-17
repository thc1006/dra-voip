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
	"cmp"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// PortReuseRun is what a run of the port reuse case saw of the relay
// port that Old, a sender of the first call FirstCall, kept sending to
// after that call: the later call that got it again, if any, how many of
// Old's datagrams reached it while that call lasted, and how many of
// them, by SSRC, the relay sent on to the later call's UAs. NotCovered
// says why the run shows no reuse with old packets in it.
type PortReuseRun struct {
	FirstCall  string         `json:"firstCall"`
	Old        netip.AddrPort `json:"old"`
	OldPort    netip.AddrPort `json:"oldPort"`
	Reuse      *Reuse         `json:"reuse,omitempty"`
	LaterEnd   time.Time      `json:"laterEnd,omitzero"`
	Stale      int            `json:"stale"`
	Forwarded  int            `json:"forwarded"`
	NotCovered string         `json:"notCovered,omitempty"`
}

// PortReuse reads udps, a capture of the run, with relay's datagrams and
// those of the later calls' UAs, at addresses later.
func PortReuse(udps []capture.UDP, relay topology.Relay, old netip.AddrPort, later []netip.Addr) PortReuseRun {
	run := PortReuseRun{Old: old}
	uses := RelayPorts(udps, []netip.Addr{relay.IP})
	ssrcs := map[uint32]bool{}
	for _, u := range udps {
		if h, _, err := rtp.Parse(u.Payload); err == nil && u.Src == old && relay.InMedia(u.Dst) && mediaKind(u.Payload) == "rtp" {
			run.OldPort = cmp.Or(run.OldPort, u.Dst)
			ssrcs[h.SSRC] = true
		}
	}
	if len(uses) == 0 || !run.OldPort.IsValid() {
		run.NotCovered = "no call through the relay, or no RTP from the old sender to it"
		return run
	}
	run.FirstCall = uses[0].CallID
	first := slices.IndexFunc(uses, func(u PortUse) bool { return u.CallID == run.FirstCall && u.Port == run.OldPort })
	if first < 0 {
		run.NotCovered = "the first call through the relay did not get the old sender's relay port"
		return run
	}
	i := slices.IndexFunc(uses, func(u PortUse) bool { return u.CallID != run.FirstCall && u.Port == run.OldPort })
	if i < 0 {
		run.NotCovered = "no later call got the old sender's relay port"
		return run
	}
	run.Reuse = &Reuse{First: uses[first], Later: uses[i]}
	run.LaterEnd = udps[len(udps)-1].At
	for _, u := range udps {
		if m, err := sipmsg.Parse(u.Payload); err == nil && m.IsRequest && m.Method == "BYE" && m.CallID == uses[i].CallID {
			run.LaterEnd = u.At
			break
		}
	}
	run.Stale = len(Stale(udps, old, *run.Reuse, run.LaterEnd))
	for _, u := range udps {
		h, _, err := rtp.Parse(u.Payload)
		if err == nil && relay.InMedia(u.Src) && slices.Contains(later, u.Dst.Addr()) && ssrcs[h.SSRC] &&
			!u.At.Before(uses[i].At) && !u.At.After(run.LaterEnd) {
			run.Forwarded++
		}
	}
	if run.Stale == 0 {
		run.NotCovered = "no packet of the old sender reached its relay port while the later call lasted"
	}
	return run
}
