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
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// m09Length is how long M09-MVP's call lasts from t0.
const m09Length = 50 * time.Second

// m09Moved are the CSeqs of ua-a's hold and resume, and m09Refused those
// of its codec change and added video. sipua counts from 1.
var m09Moved, m09Refused = []uint32{2, 3}, []uint32{4, 5}

// redirected returns why a and b, ua-a's and ua-b's sip.log, do not show
// ua-a's re-INVITEs cs reach ua-b and get 200. lacksA and lacksB say what
// is not in a and b.
func redirected(a, b []SIPLine, cs []uint32) (fails, lacksA, lacksB []string) {
	for _, c := range cs {
		if !reached(b, c) {
			lacksB = append(lacksB, fmt.Sprintf("re-INVITE %d did not reach ua-b", c))
		} else if final(b, true, c).Status == 0 {
			lacksB = append(lacksB, fmt.Sprintf("ua-b sent no final response to re-INVITE %d", c))
		}
		switch got := final(a, false, c); got.Status {
		case 200:
		case 0:
			lacksA = append(lacksA, fmt.Sprintf("ua-a got no final response to re-INVITE %d", c))
		default:
			fails = append(fails, fmt.Sprintf("ua-a got %q to re-INVITE %d, want 200", got.Start, c))
		}
	}
	return fails, lacksA, lacksB
}

// exchanged returns why reqs, the NG requests of call callID to its
// relay, do not hold one offer and then one answer for each re-INVITE of
// cs, a resend counted once, that the relay's journal, records, shows
// accepted if it was kept; missing names the requests that reqs lacks.
func exchanged(reqs []ngstream.Message, records []journal.Record, kept bool, callID string, cs []uint32) (fails, missing []string) {
	for _, c := range cs {
		var order []string
		for _, cmd := range []string{"offer", "answer"} {
			var ids []string
			for _, r := range reqs {
				id := ngString(r, "dra-request-id")
				if ngString(r, "command") == cmd && strings.HasPrefix(id, requestPrefix(callID, c)) && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			switch {
			case len(ids) == 0:
				missing = append(missing, fmt.Sprintf("re-INVITE %d: no %s", c, cmd))
				continue
			case len(ids) > 1:
				fails = append(fails, fmt.Sprintf("re-INVITE %d: %ss %q, want one", c, cmd, ids))
			case kept && !replied(records, ids[0]):
				fails = append(fails, fmt.Sprintf("re-INVITE %d: the relay did not accept the %s %s", c, cmd, ids[0]))
			}
			order = append(order, ids[0])
		}
		first := func(id string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool { return ngString(r, "dra-request-id") == id })
		}
		if len(order) == 2 && first(order[1]) < first(order[0]) {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: its answer came before its offer", c))
		}
	}
	return fails, missing
}

// M09 judges a run of M09-MVP: ua-a's hold and resume succeed, each with
// an offer and an answer at the relay, and its codec change and added
// video get 488 before any NG request. The call stays on its relay.
func M09(r Run) []g1.Observation {
	t0, cs, c := r.setUp(m09Length)
	t := r.Topology
	a, _ := t.UA(r.A.Name)
	b, _ := t.UA(r.B.Name)
	kam, aSIP, bSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort), netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(b.IP, t.SIPPort)
	lost := c.Lost
	if _, ok := firstSIP(r.Bridge, aSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "BYE" }); !ok {
		lost = cmp.Or(lost, "the bridge capture has no BYE from ua-a")
	}

	fails, lacksA, lacksB := redirected(r.answers(c.ID, m09Moved), r.B.SIP, m09Moved)
	fails, voids := r.logged(fails, lacksA, lacksB)
	reqs, err := requests(r.Bridge, kam.Addr(), netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), c.ID)
	records, kept := r.Journals[c.Relay.Name]
	more, missing := exchanged(reqs, records, kept, c.ID, m09Moved)
	fails = slices.Concat(fails, r.wrongEnd(c, t0, m09Length), more, r.byeKept(c))
	if !kept {
		voids = append(voids, "no journal of "+cmp.Or(c.Relay.Name, "the call's relay"))
		voids = append(voids, r.unread("journals/"+c.Relay.Name+".journal")...)
	}
	if err != nil {
		voids = append(voids, "the bridge capture: "+err.Error())
	}
	// A lost datagram may be a second offer.
	if lost != "" {
		voids = append(voids, lost)
	}
	if lost != "" || err != nil {
		voids = append(voids, missing...)
	} else {
		fails = append(fails, missing...)
	}

	refusals, lacks := refused488(r.answers(c.ID, m09Refused), r.B.SIP, m09Refused, m09Refused[0])
	refusals, refusedVoids := r.logged(refusals, lacks, nil)
	if n := len(m09Moved) + len(m09Refused); len(cs) > n {
		refusals = append(refusals, fmt.Sprintf("ua-a sent re-INVITEs %v, want %d", cs, n))
	}
	refusals = append(refusals, passedOn(r.Bridge, kam, bSIP, c.ID, m09Refused)...)
	ng, ngVoids := unsent(r.Bridge, kam, aSIP, r.gates(), c.ID, m09Refused, m09Moved...)
	if lost != "" {
		refusedVoids, ngVoids = append(refusedVoids, lost), append(ngVoids, lost)
	}
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation("m09-direction", fails, voids),
		g1.NewObservation("m09-refused", refusals, refusedVoids),
		g1.NewObservation("m09-ng", ng, ngVoids),
		g1.NewObservation("m09-block", block, blockVoids),
	}
}
