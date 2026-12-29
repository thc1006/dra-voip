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
	"fmt"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// NG14 judges a run of NG14's variant cancel as M13 does its own: ua-a
// cancels each of its two re-INVITEs, which ua-b then ends with 487, and
// the call and its media stay.
func NG14(r Run, queries []Query) (obs []g1.Observation, notes []string) {
	return r.reinvited("ng14", m13Length, []int{487, 487}, nil, queries, restored)
}

// canceled returns r without the CANCELs of the re-INVITEs that end with
// 487 by codes, and without the 2xx to them, so that any other CANCEL ends
// the call too early. lacksA and lacksB say which of them ua-a's and
// ua-b's sip.log do not have.
func (r Run) canceled(codes []int) (without Run, lacksA, lacksB []string) {
	for i, code := range codes {
		if code != 487 {
			continue
		}
		c := uint32(i + 2) // sipua's first INVITE has CSeq 1
		planned := func(l SIPLine) bool { return l.Method == "CANCEL" && l.CSeq == c && l.Status < 300 }
		has := func(lines []SIPLine) bool {
			return slices.ContainsFunc(lines, func(l SIPLine) bool { return planned(l) && l.Status == 0 })
		}
		if !has(r.A.SIP) {
			lacksA = append(lacksA, fmt.Sprintf("ua-a sent no CANCEL of re-INVITE %d", c))
		}
		if !has(r.B.SIP) {
			lacksB = append(lacksB, fmt.Sprintf("the CANCEL of re-INVITE %d did not reach ua-b", c))
		}
		r.A.SIP = slices.DeleteFunc(slices.Clone(r.A.SIP), planned)
		r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), planned)
		r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
			m, err := sipmsg.Parse(u.Payload)
			return err == nil && planned(SIPLine{Status: m.Status, CSeq: m.CSeqNum, Method: m.CSeqMethod})
		})
	}
	return r, lacksA, lacksB
}

// cancelsKept returns which of ua-a's CANCELs of re-INVITEs cs Kamailio did
// not send on to ua-b, if a whole bridge capture shows it. ua-b's log cannot,
// as its sipua fails without the CANCEL. Kamailio holds a CANCEL until
// ua-b's 100.
func (r Run) cancelsKept(c call, cs []uint32) (kept []string) {
	a, _ := r.Topology.UA(r.A.Name)
	b, _ := r.Topology.UA(r.B.Name)
	aSIP, bSIP := netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(b.IP, r.Topology.SIPPort)
	kam := netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort)
	for _, cseq := range cs {
		isCANCEL := func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "CANCEL" && m.CSeqNum == cseq }
		cancel, canceled := firstSIP(r.Bridge, aSIP, kam, c.ID, isCANCEL)
		trying, tried := firstSIP(r.Bridge, bSIP, kam, c.ID, func(m sipmsg.Message) bool {
			return m.Status == 100 && m.CSeqMethod == "INVITE" && m.CSeqNum == cseq
		})
		_, sent := firstSIP(r.Bridge, kam, bSIP, c.ID, isCANCEL)
		due := cancel.At
		if trying.At.After(due) {
			due = trying.At
		}
		if canceled && tried && !sent && c.Lost == "" && r.wentOn(due) {
			kept = append(kept, fmt.Sprintf("Kamailio got ua-a's CANCEL of re-INVITE %d and sent ua-b none", cseq))
		}
	}
	return kept
}
