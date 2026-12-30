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
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// ReadNG15 judges NG15's variant untracked as ReadM19 does M19.
func ReadNG15(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return NG15(r, queries, readRelay(dir, r.Unread))
	})
}

// NG15 judges M19's call through a Kamailio whose offers have no flag
// track-state: RTPengine has no checkpoint to roll back to, and Kamailio
// must restore the call's last exchange after each refused rollback. A run
// with the flag is not one of this variant.
func NG15(r Run, queries []Query, relay RelayLog) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	_, _, c := r.setUp(m13Length)
	reqs, _ := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), c.ID)
	if slices.ContainsFunc(reqs, tracked) {
		return r.otherImage(kase, m13Length, queries, "Kamailio's offers have the flag track-state")
	}
	return r.rollbacks(kase, m13Length, queries, relay, fellBack, "0")
}

// fellBack returns why reqs do not hold, after the offer of each re-INVITE
// cs, a rollback of it and then the restore that restored checks.
func fellBack(reqs []ngstream.Message, callID string, cs, accepted []uint32) (fails, missing, notes []string) {
	fails, missing, notes = restored(reqs, callID, cs, accepted)
	for _, c := range cs {
		prefix := requestPrefix(callID, c)
		find := func(suffix string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool {
				id := ngString(r, "dra-request-id")
				return strings.HasPrefix(id, prefix) && strings.HasSuffix(id, suffix)
			})
		}
		offer, rollback, restore := find("-ro"), find("-rb"), find("-xo")
		switch {
		case rollback < 0:
			missing = append(missing, fmt.Sprintf("re-INVITE %d: no query %s...-rb", c, prefix))
		case rollback < offer:
			fails = append(fails, fmt.Sprintf("re-INVITE %d: the rollback came before its offer", c))
		case restore >= 0 && restore < rollback:
			fails = append(fails, fmt.Sprintf("re-INVITE %d: the restore came before the rollback", c))
		}
	}
	return fails, missing, notes
}
