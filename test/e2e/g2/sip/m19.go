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
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// rollbackCall is what g2.cfg puts before the Call-ID of a rollback.
const rollbackCall = "dra-rollback:"

// M19 judges a run of M13's variant refuse in which Kamailio asks the
// relay, with RTPengine 26.3, to roll each refused re-INVITE back.
func M19(r Run, queries []Query) (obs []g1.Observation, notes []string) {
	return r.refusals("m19", m13Codes, queries, rolledBack)
}

// rolledBack returns why reqs, the NG requests of call callID to its relay,
// do not hold after the offer of each re-INVITE cs, which must have the flag
// track-state, a rollback of it, or that they hold a restore. missing names
// the requests that reqs lacks.
func rolledBack(reqs []ngstream.Message, callID string, cs []uint32) (fails, missing, notes []string) {
	for _, c := range cs {
		prefix := requestPrefix(callID, c)
		find := func(cmd, suffix string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool {
				id := ngString(r, "dra-request-id")
				return ngString(r, "command") == cmd && strings.HasPrefix(id, prefix) && strings.HasSuffix(id, suffix)
			})
		}
		offer, rollback := find("offer", "-ro"), find("query", "-rb")
		if offer < 0 {
			missing = append(missing, fmt.Sprintf("re-INVITE %d: no offer %s...-ro", c, prefix))
		} else if flags, _ := reqs[offer].Value["flags"].([]any); !slices.Contains(flags, any("track-state")) {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: its offer has no flag track-state", c))
		}
		switch {
		case rollback < 0:
			missing = append(missing, fmt.Sprintf("re-INVITE %d: no query %s...-rb", c, prefix))
		case rollback < offer:
			fails = append(fails, fmt.Sprintf("re-INVITE %d: the rollback came before its offer", c))
		case offer >= 0:
			notes = append(notes, fmt.Sprintf("re-INVITE %d: %v from its offer to the rollback", c, reqs[rollback].At.Sub(reqs[offer].At)))
		}
		if find("offer", "-xo") >= 0 || find("answer", "-xa") >= 0 {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: Kamailio restored the call's last exchange", c))
		}
	}
	return fails, missing, notes
}
