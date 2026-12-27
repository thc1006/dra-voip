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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Kill is the driver's record of the kill of a process of the call's relay,
// which it asked for at From and knew done at To, by the host's clock, the
// bridge capture's. Alive says that the process was there until then.
type Kill struct {
	Comm     string    `json:"comm"`
	Alive    bool      `json:"alive"`
	From, To time.Time `json:"-"`
}

const (
	killFile      = "kill.json"
	killTimesFile = "kill-times.txt"
	kamailioLog   = "kamailio.log"
)

// restoreLine is what g2.cfg logs of a rollback or restore that failed.
var restoreLine = regexp.MustCompile(`(?m)<script>: ((?:G2-RESTORE-|G2-PENDING-OFFER-FAILED|G4-ROLLBACK-REFUSED).*) ci=(\S+)$`)

// NG15Killed judges a call whose relay's RTPengine or gate is killed after
// the offer of its re-INVITE and before ua-b refuses it. The relay ends with
// either, so the rollback gets no reply: Kamailio must send it with the
// call's claim and epoch, log its outcome as unknown and send no restore.
// log is Kamailio's.
func NG15Killed(r Run, k Kill, log string) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	_, cs, c := r.setUp(m13Length)
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	reqs, err := requests(r.Bridge, r.Topology.Kamailio.IP, gate, c.ID)
	var fails, missing, voids []string
	if err != nil {
		voids = append(voids, "the bridge capture: "+err.Error())
	}
	if lost := r.bridgeLost(); lost != "" {
		voids = append(voids, lost)
	}
	if len(cs) != 1 {
		voids = append(voids, fmt.Sprintf("%d re-INVITEs of ua-a are known, want 1", len(cs)))
		cs = []uint32{0}
	}
	prefix := requestPrefix(c.ID, cs[0])
	at := func(reqs []ngstream.Message, suffix string) []ngstream.Message {
		return slices.DeleteFunc(slices.Clone(reqs), func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return !strings.HasPrefix(id, prefix) || !strings.HasSuffix(id, suffix)
		})
	}
	queries, _ := requests(r.Bridge, r.Topology.Kamailio.IP, gate, rollbackCall+c.ID)
	offers, rollbacks := at(reqs, "-ro"), at(queries, "-rb")

	// The kill is the driver's to place.
	killed := r.unread(killFile, killTimesFile)
	if len(killed) == 0 {
		switch {
		case !k.Alive:
			killed = append(killed, "the relay's "+k.Comm+" was gone before the kill")
		case len(offers) == 0 || !offers[0].At.Before(k.From) || len(rollbacks) > 0 && !k.To.Before(rollbacks[0].At):
			killed = append(killed, "the kill did not fall between the re-INVITE's offer and its rollback")
		case len(rollbacks) == 0 && final(r.B.SIP, true, cs[0]).Status == 0:
			killed = append(killed, "ua-b refused no re-INVITE, so no rollback was due")
		case len(rollbacks) > 0:
			notes = append(notes, fmt.Sprintf("%s was killed %v before the rollback", k.Comm, rollbacks[0].At.Sub(k.To)))
		}
	}

	switch {
	case len(rollbacks) == 0:
		missing = append(missing, "no query "+prefix+"...-rb")
	default:
		for _, key := range []string{"dra-claim-uid", "dra-relay-epoch"} {
			if got := ngString(rollbacks[0], key); got != c.Keys[key] {
				fails = append(fails, fmt.Sprintf("the rollback has %s %q, the call's offer %q", key, got, c.Keys[key]))
			}
		}
		if i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Src == gate && u.At.After(rollbacks[0].At) }); i >= 0 {
			fails = append(fails, fmt.Sprintf("the relay's address answered %v after the rollback", r.Bridge[i].At.Sub(rollbacks[0].At)))
		}
	}
	if len(at(reqs, "-xo"))+len(at(reqs, "-xa")) > 0 {
		fails = append(fails, "Kamailio restored the call's last exchange")
	}
	obs = append(obs, r.judged(kase+"-ng", fails, missing, voids))

	want := fmt.Sprintf("G2-RESTORE-UNKNOWN rc=-6 set=%d", c.Relay.SetID)
	fails, missing = nil, nil
	var lines []string
	for _, m := range restoreLine.FindAllStringSubmatch(log, -1) {
		if m[2] == c.ID {
			lines = append(lines, m[1])
		}
	}
	for _, l := range lines {
		if l != want {
			fails = append(fails, "Kamailio logged "+l)
		}
	}
	switch n := len(lines); {
	case n == 0:
		missing = append(missing, "Kamailio's log has no "+want+" of the call")
	case n > 1:
		fails = append(fails, fmt.Sprintf("Kamailio logged %d outcomes of one rollback", n))
	}
	obs = append(obs, r.judged(kase+"-unknown", fails, missing, r.unread(kamailioLog)))

	return append(obs, g1.NewObservation(kase+"-precondition", nil, killed)), notes
}

// judged is the observation of kind for fails and missing, which only voids
// it beside voids or when the driver stopped a UA.
func (r Run) judged(kind string, fails, missing, voids []string) g1.Observation {
	if r.Stopped != "" {
		voids = append(voids, r.Stopped)
	}
	if len(voids) > 0 {
		return g1.NewObservation(kind, fails, slices.Concat(voids, missing))
	}
	return g1.NewObservation(kind, append(fails, missing...), nil)
}
