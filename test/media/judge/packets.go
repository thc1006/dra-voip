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

package judge

import (
	"fmt"
	"net/netip"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// Belongs reports whether u is a datagram of the call with legs l: its
// source or destination address is one of the call's UAs, or an address
// and port the relay gave this call.
func (l Legs) Belongs(u capture.UDP) bool {
	return l.party(u.Src) || l.party(u.Dst)
}

// party reports whether a is one of the call's UAs, at any port, or one
// of the relay's endpoints for it.
func (l Legs) party(a netip.AddrPort) bool {
	return l.ua(a.Addr()) || a == l.RelayForCaller.RTP || a == l.RelayForCaller.RTCP ||
		a == l.RelayForCallee.RTP || a == l.RelayForCallee.RTCP
}

func (l Legs) ua(a netip.Addr) bool {
	return a == l.Caller.RTP.Addr() || a == l.Caller.RTCP.Addr() || a == l.Callee.RTP.Addr() || a == l.Callee.RTCP.Addr()
}

// media reports whether a is where one of the call's legs sends.
func (l Legs) media(a netip.AddrPort) bool {
	for _, e := range []Endpoint{l.Caller, l.Callee, l.RelayForCaller, l.RelayForCallee} {
		if a == e.RTP || a == e.RTCP {
			return true
		}
	}
	return false
}

// JudgePackets judges the datagrams udps seen at capture point point of
// the call d with legs l. It fails on a datagram sent from one UA straight
// to the other, and on one sent to the call's media from outside the
// call; a second call on the same relay is outside it only when it sends
// here.
// When the IP fragment counters rose over the capture, its fragments are
// the analyzer's input only, and the judgment notes so.
func JudgePackets(d Direction, l Legs, udps []capture.UDP, point string, fragmentsRaised bool) Judgment {
	j := Judgment{Direction: d, Kind: Packets, Result: Holds, Evidence: []string{point}}
	if fragmentsRaised {
		j.Notes = []string{"the IP fragment counters rose during the capture: its fragments are the analyzer's input only, not evidence of what was sent"}
	}
	var direct, foreign []capture.UDP
	for _, u := range udps {
		switch {
		case l.ua(u.Src.Addr()) && l.ua(u.Dst.Addr()):
			direct = append(direct, u)
		case l.media(u.Dst) && !l.party(u.Src):
			foreign = append(foreign, u)
		}
	}
	for _, f := range []struct {
		what string
		us   []capture.UDP
	}{{"direct between the UAs", direct}, {"from outside the call", foreign}} {
		if len(f.us) == 0 {
			continue
		}
		u := f.us[0]
		j.Result = Fail
		j.Reasons = append(j.Reasons, Content(Packets).Reason(fmt.Sprintf("%d %s, first %v to %v at %s",
			len(f.us), f.what, u.Src, u.Dst, u.At.Format("15:04:05.000"))))
		for _, u := range f.us {
			if j.EvidenceFrom.IsZero() || u.At.Before(j.EvidenceFrom) {
				j.EvidenceFrom = u.At
			}
			j.EvidenceTo = latest(j.EvidenceTo, u.At)
		}
	}
	return j
}
