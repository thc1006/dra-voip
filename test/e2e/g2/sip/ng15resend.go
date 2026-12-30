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
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// ReadNG15Resend judges NG15's variant resend as ReadM19 does M19, with the
// capture of the gate's connection to RTPengine.
func ReadNG15Resend(dir, sha, env string) ([]g1.Observation, []string, error) {
	backend, err := gatefault.CountedBackend(filepath.Join(dir, "capture"))
	if err != nil {
		err = errors.New(g0a.MaskText(dir, err.Error()))
	}
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return NG15Resend(r, queries, readRelay(dir, r.Unread), backend, err)
	})
}

// NG15Resend judges M19's call when the driver sends its two rollbacks once
// more, unchanged, before the BYE: the gate must give each the reply that
// Kamailio got, and RTPengine must get each rollback once. backendErr says
// why backend, what the gate and RTPengine sent, is not whole.
func NG15Resend(r Run, queries []Query, relay RelayLog, backend []ngstream.Direction, backendErr error) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	obs, notes = r.rollbacks(kase, m13Length, queries, relay, rolledBack, "1")
	_, cs, c := r.setUp(m13Length)
	kam, gate := r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	a, _ := r.Topology.UA(r.A.Name)
	bye, ended := firstSIP(r.Bridge, netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(kam, r.Topology.SIPPort), c.ID,
		func(m sipmsg.Message) bool { return m.Method == "BYE" })
	var fails, missing, voids []string
	if c.Lost != "" {
		voids = append(voids, c.Lost)
	}
	rollbacks, _ := requests(r.Bridge, kam, gate, rollbackCall+c.ID)
	if len(rollbacks) < len(m13Codes) {
		voids = append(voids, fmt.Sprintf("Kamailio sent %d rollbacks, want %d", len(rollbacks), len(m13Codes)))
	}
	for _, q := range rollbacks {
		id := ngString(q, "dra-request-id")
		cookie := []byte(q.Cookie + " ")
		// Kamailio sends a request again from the same port.
		find := func(is func(capture.UDP) bool) (capture.UDP, bool) {
			i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, cookie) && is(u) })
			if i < 0 {
				return capture.UDP{}, false
			}
			return r.Bridge[i], true
		}
		first, _ := find(func(u capture.UDP) bool { return u.Dst == gate })
		again, sent := find(func(u capture.UDP) bool { return u.Dst == gate && u.Src != first.Src })
		want, answered := find(func(u capture.UDP) bool { return u.Src == gate && u.Dst == first.Src })
		got, replied := find(func(u capture.UDP) bool { return u.Src == gate && u.Dst == again.Src })
		switch {
		case !sent || !bytes.Equal(again.Payload, first.Payload):
			voids = append(voids, id+" was not sent again as it was")
		case !answered || !want.At.Before(again.At) || !ended || !again.At.Before(bye.At):
			voids = append(voids, id+" was not sent again between its reply and the BYE")
		case !replied:
			missing = append(missing, id+" got no reply when sent again")
		case !bytes.Equal(got.Payload, want.Payload):
			fails = append(fails, fmt.Sprintf("%s got the reply %q when sent again, and %q at first", id, got.Payload, want.Payload))
		}
	}
	switch n := len(exchanges(backend, c.ID, "rollback")); {
	case n > len(cs) && len(cs) > 0:
		fails = append(fails, fmt.Sprintf("RTPengine got %d rollbacks of %d re-INVITEs", n, len(cs)))
	case n < len(cs):
		missing = append(missing, fmt.Sprintf("RTPengine got %d rollbacks of %d re-INVITEs", n, len(cs)))
	}
	if backendErr != nil {
		voids = append(voids, "the capture of the gate's connection to RTPengine: "+backendErr.Error())
	}
	return append(obs, judged(kase+"-resend", fails, missing, voids)), notes
}
