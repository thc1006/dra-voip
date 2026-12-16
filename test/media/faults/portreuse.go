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
// them, by SSRC, the relay sent on to the later call's UAs. Learned is
// when the relay got the first packet of a later UA on that port, and
// ForwardedAfter counts those of Old's packets sent on that reached the
// port after it. LaterMedia counts, for each later UA, the RTP packets of
// other SSRCs the relay sent it while the later call lasted. NotCovered
// says why the run shows no reuse with old packets in it.
type PortReuseRun struct {
	FirstCall      string         `json:"firstCall"`
	Old            netip.AddrPort `json:"old"`
	OldPort        netip.AddrPort `json:"oldPort"`
	Reuse          *Reuse         `json:"reuse,omitempty"`
	LaterEnd       time.Time      `json:"laterEnd,omitzero"`
	Stale          int            `json:"stale"`
	Forwarded      int            `json:"forwarded"`
	Learned        time.Time      `json:"learned,omitzero"`
	ForwardedAfter int            `json:"forwardedAfter"`
	LaterMedia     []int          `json:"laterMedia"`
	NotCovered     string         `json:"notCovered,omitempty"`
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
	// When each packet of an old SSRC first reached the port: an old packet
	// sent on counts as after Learned by its arrival, not by when it left.
	type id struct {
		ssrc uint32
		seq  uint16
	}
	in := map[id]time.Time{}
	for _, u := range udps {
		if h, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == run.OldPort && ssrcs[h.SSRC] {
			if _, ok := in[id{h.SSRC, h.Seq}]; !ok {
				in[id{h.SSRC, h.Seq}] = u.At
			}
		}
	}
	for _, u := range udps {
		if u.Dst == run.OldPort && slices.Contains(later, u.Src.Addr()) && !u.At.Before(uses[i].At) {
			run.Learned = u.At
			break
		}
	}
	run.LaterMedia = make([]int, len(later))
	for _, u := range udps {
		h, _, err := rtp.Parse(u.Payload)
		k := slices.Index(later, u.Dst.Addr())
		if err != nil || !relay.InMedia(u.Src) || k < 0 || u.At.Before(uses[i].At) || u.At.After(run.LaterEnd) {
			continue
		}
		if !ssrcs[h.SSRC] {
			run.LaterMedia[k]++
			continue
		}
		run.Forwarded++
		// One that never reached the port counts as after.
		if at, ok := in[id{h.SSRC, h.Seq}]; !run.Learned.IsZero() && (!ok || at.After(run.Learned)) {
			run.ForwardedAfter++
		}
	}
	if run.Stale == 0 {
		run.NotCovered = "no packet of the old sender reached its relay port while the later call lasted"
	}
	return run
}
