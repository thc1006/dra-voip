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
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// gateDeadline is how long the gate waits for RTPengine's reply before the
// outcome is unknown: internal/relay's ngDeadline.
const gateDeadline = 500 * time.Millisecond

// ReadNG15Late judges NG15's variant late as ReadM19 does M19.
func ReadNG15Late(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return NG15Late(r, queries, readRelay(dir, r.Unread))
	})
}

// NG15Late judges M19's call when RTPengine's reply to the first rollback
// comes after the gate's deadline and within its drain: Kamailio must get
// that reply, once the deadline is over, and both rollbacks must hold as in
// M19. A relay's log without the late reply voids the row.
func NG15Late(r Run, queries []Query, relay RelayLog) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	obs, notes = r.rollbacks(kase, m13Length, queries, relay, rolledBack, "1")
	_, _, c := r.setUp(m13Length)
	kam, gate := r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	voids := r.unread("relay.log")
	if c.Lost != "" {
		voids = append(voids, c.Lost)
	}
	rollbacks, _ := requests(r.Bridge, kam, gate, rollbackCall+c.ID)
	if len(rollbacks) == 0 {
		return append(obs, g1.NewObservation(kase+"-late", nil, append(voids, "Kamailio sent no rollback"))), notes
	}
	first := rollbacks[0]
	id := ngString(first, "dra-request-id")
	late := strings.Contains(relay.Log, `msg="NG reply after the deadline, recorded" request=`+id+"\n")
	if !late {
		voids = append(voids, "the relay's log has no late reply to "+id)
	}
	var fails, missing []string
	sent := 0
	var reply *capture.UDP
	for i, u := range r.Bridge {
		switch {
		case !strings.HasPrefix(string(u.Payload), first.Cookie+" "):
		case u.Dst == gate:
			sent++
		case u.Src == gate && reply == nil:
			reply = &r.Bridge[i]
		}
	}
	if reply == nil {
		missing = append(missing, "Kamailio got no reply to "+id)
	} else {
		took := reply.At.Sub(first.At)
		if late && took < gateDeadline {
			fails = append(fails, fmt.Sprintf("Kamailio got the reply to %s after %v, before the gate's deadline", id, took))
		}
		if !strings.HasSuffix(string(reply.Payload), " d6:result2:oke") {
			fails = append(fails, fmt.Sprintf("Kamailio got the reply %q to %s", reply.Payload, id))
		}
		notes = append(notes, fmt.Sprintf("Kamailio sent %s %d times and got its reply after %v", id, sent, took))
	}
	return append(obs, judged(kase+"-late", fails, missing, voids)), notes
}
