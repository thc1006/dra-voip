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
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// ReadNG15Race judges NG15's variant race as ReadM19 does M19, with the
// capture of the gate's connection to RTPengine.
func ReadNG15Race(dir, sha, env string) ([]g1.Observation, []string, error) {
	backend, err := gatefault.CountedBackend(filepath.Join(dir, "capture"))
	if err != nil {
		err = errors.New(g0a.MaskText(dir, err.Error()))
	}
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return NG15Race(r, queries, readRelay(dir, r.Unread), backend, err)
	})
}

// NG15Race judges M19's call when ua-b sends a re-INVITE of its own right
// after its first refusal, before Kamailio has the reply to the rollback:
// both rollbacks must hold as in M19, RTPengine must get ua-b's offer after
// the rollback, which would undo it, and then its answer, and ua-b must get
// 200. backendErr says why backend, what the gate and RTPengine sent, is
// not whole.
func NG15Race(r Run, queries []Query, relay RelayLog, backend []ngstream.Direction, backendErr error) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	obs, notes = r.rollbacks(kase, m13Length, queries, relay, rolledBack, "1")
	_, _, c := r.setUp(m13Length)
	b, _ := r.Topology.UA(r.B.Name)
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	kam, bSIP := netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort), netip.AddrPortFrom(b.IP, r.Topology.SIPPort)
	var fails, missing, voids []string
	if c.Lost != "" {
		voids = append(voids, c.Lost)
	}
	if backendErr != nil {
		voids = append(voids, "the capture of the gate's connection to RTPengine: "+backendErr.Error())
	}
	invite, invited := firstSIP(r.Bridge, bSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.Method == "INVITE" })
	rollbacks, _ := requests(r.Bridge, kam.Addr(), gate, rollbackCall+c.ID)
	replied := -1
	if len(rollbacks) > 0 {
		replied = slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
			return u.Src == gate && strings.HasPrefix(string(u.Payload), rollbacks[0].Cookie+" ")
		})
	}
	if invited && len(rollbacks) > 0 && replied < 0 {
		voids = append(voids, "the gate sent no reply to the first rollback")
		return append(obs, judged(kase+"-race", nil, nil, voids)), notes
	}
	if !invited || replied < 0 || !invite.At.Before(r.Bridge[replied].At) {
		voids = append(voids, "ua-b sent no re-INVITE before the reply to the rollback")
		return append(obs, judged(kase+"-race", nil, nil, voids)), notes
	}
	// The rollback follows the first refusal, so one after it is another.
	refusal, refused := firstSIP(r.Bridge, bSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.Status >= 300 && m.CSeqMethod == "INVITE" })
	switch {
	case !refused || refusal.At.After(rollbacks[0].At):
		voids = append(voids, "the bridge capture has no refusal of ua-b before the rollback")
	case !refusal.At.Before(invite.At):
		voids = append(voids, "ua-b sent its re-INVITE before its first refusal")
		return append(obs, judged(kase+"-race", nil, nil, voids)), notes
	}
	notes = append(notes, fmt.Sprintf("ua-b's re-INVITE came %v before the rollback's reply", r.Bridge[replied].At.Sub(invite.At)))

	done, ok := firstSIP(r.Bridge, kam, bSIP, c.ID, func(m sipmsg.Message) bool {
		return m.Status >= 200 && m.CSeqMethod == "INVITE" && m.CSeqNum == invite.CSeqNum
	})
	switch {
	case !ok:
		missing = append(missing, "ua-b got no final response to its re-INVITE")
	case done.Status != 200:
		fails = append(fails, fmt.Sprintf("ua-b got %d to its re-INVITE, want 200", done.Status))
	}
	// Each side's From tag is its own in all that it sends.
	of := func(cmd, tag string) (at []ngstream.Message) {
		for _, e := range exchanges(backend, c.ID, cmd) {
			if ngString(e.req, "from-tag") == tag {
				at = append(at, e.req)
			}
		}
		return at
	}
	undone, offers := exchanges(backend, c.ID, "rollback"), of("offer", invite.FromTag)
	switch {
	case len(undone) == 0:
		missing = append(missing, "RTPengine got no rollback")
	case len(offers) == 0:
		missing = append(missing, "RTPengine got no offer of ua-b's re-INVITE")
	default:
		last := offers[len(offers)-1].At
		if last.Before(undone[0].req.At) {
			fails = append(fails, "RTPengine got the rollback after ua-b's offer, and no offer of it again")
		}
		answers := exchanges(backend, c.ID, "answer")
		if !slices.ContainsFunc(answers, func(e exchange) bool { return e.req.At.After(last) }) {
			missing = append(missing, "RTPengine got no answer to ua-b's offer")
		}
	}
	return append(obs, judged(kase+"-race", fails, missing, voids)), notes
}
