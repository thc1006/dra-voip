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
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// RTCPPoint is a capture point that every leg of the call passes, with
// the call's RTCP datagrams it saw.
type RTCPPoint struct {
	Point Point
	RTCP  []capture.UDP
}

// RTCPLegs judges, for M01 alone, that every leg of the call d with legs
// l carries RTCP at each capture point. A point not whole over its
// interval gives a void capture-completeness judgment, and voids the rtcp
// judgment, which is all that M02 keeps, unless a whole point fails it; a
// missing leg at a whole point fails under content/rtcp-missing; no point
// at all is void too. A failure's evidence is the whole interval. Which
// ports the RTCP used is RTCPSeen's to judge, so a leg here is its two
// hosts.
func RTCPLegs(d Direction, l Legs, points []RTCPPoint) []Judgment {
	j := Judgment{Direction: d, Kind: RTCP, Result: Holds}
	var voids []Judgment
	ua := [2]netip.Addr{l.Caller.RTP.Addr(), l.Callee.RTP.Addr()}
	relay := [2]netip.Addr{l.RelayForCaller.RTP.Addr(), l.RelayForCallee.RTP.Addr()}
	if len(points) == 0 {
		return []Judgment{{Direction: d, Kind: CaptureCompleteness, Result: Void,
			Reasons: []string{ObservationCaptureReady.Reason("no capture point")}}}
	}
	for _, p := range points {
		j.Evidence = append(j.Evidence, p.Point.ID)
		if ok, why, _ := p.Point.Check(); !ok {
			voids = append(voids, Judgment{Direction: d, Kind: CaptureCompleteness, Result: Void, Reasons: why,
				Evidence: []string{p.Point.ID}, EvidenceFrom: p.Point.Need.From, EvidenceTo: p.Point.Need.To})
			continue
		}
		for i := range 2 {
			for _, leg := range [][2]netip.Addr{{ua[i], relay[i]}, {relay[i], ua[i]}} {
				if !slices.ContainsFunc(p.RTCP, func(u capture.UDP) bool { return u.Src.Addr() == leg[0] && u.Dst.Addr() == leg[1] }) {
					j.Result = Fail
					j.EvidenceFrom, j.EvidenceTo = p.Point.Need.From, p.Point.Need.To
					j.Reasons = append(j.Reasons, ContentRTCPMissing.Reason(fmt.Sprintf("%s: no RTCP from %v to %v", p.Point.ID, leg[0], leg[1])))
				}
			}
		}
	}
	if j.Result == Holds && voids != nil {
		j.Result = Void
		for _, v := range voids {
			j.Reasons = append(j.Reasons, v.Reasons...)
		}
	}
	return append([]Judgment{j}, voids...)
}

// RTCPLeg is what was seen of RTCP from Src to Dst: how many datagrams,
// the CNAMEs their SDES named and the longest time between two. These
// are recorded, not judged.
type RTCPLeg struct {
	Src, Dst        netip.AddrPort
	Count           int
	CNAMEs          []string
	LongestInterval time.Duration
}

// RTCPRecord returns the RTCPLeg of each source and destination in rtcp,
// in the order first seen.
func RTCPRecord(rtcp []capture.UDP) []RTCPLeg {
	var out []RTCPLeg
	last := map[[2]netip.AddrPort]time.Time{}
	for _, u := range rtcp {
		k := [2]netip.AddrPort{u.Src, u.Dst}
		i := slices.IndexFunc(out, func(r RTCPLeg) bool { return r.Src == u.Src && r.Dst == u.Dst })
		if i < 0 {
			out = append(out, RTCPLeg{Src: u.Src, Dst: u.Dst})
			i = len(out) - 1
		} else {
			out[i].LongestInterval = max(out[i].LongestInterval, u.At.Sub(last[k]))
		}
		last[k] = u.At
		out[i].Count++
		for _, c := range cnames(u.Payload) {
			if !slices.Contains(out[i].CNAMEs, c) {
				out[i].CNAMEs = append(out[i].CNAMEs, c)
			}
		}
	}
	return out
}

// cnames returns the CNAME items of the SDES packets in a compound.
func cnames(b []byte) []string {
	var out []string
	for off := 0; off+4 <= len(b); {
		end := min(off+(int(binary.BigEndian.Uint16(b[off+2:off+4]))+1)*4, len(b))
		if b[off+1] == 202 {
			// Items follow each chunk's SSRC; a zero type ends the chunk.
			for i, chunks := off+4, int(b[off]&0x1f); chunks > 0 && i+4 <= end; chunks-- {
				i += 4
				for i+2 <= end && b[i] != 0 {
					n := int(b[i+1])
					if b[i] == 1 && i+2+n <= end {
						out = append(out, string(b[i+2:i+2+n]))
					}
					i += 2 + n
				}
				i = (i + 4) &^ 3
			}
		}
		off = end
	}
	return out
}
