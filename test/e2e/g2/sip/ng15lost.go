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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// endedFile has the time by which the driver saw Kamailio's first process gone.
const endedFile = "restart/ended-at.txt"

// ReadNG15Lost judges NG15's variant kamailio-lost in dir, with Kamailio's
// restart and its log since then.
func ReadNG15Lost(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	var ended time.Time
	at, err := os.ReadFile(filepath.Join(dir, endedFile))
	if err == nil {
		err = hostTime(&ended)(at)
	}
	if err != nil {
		r.Unread[endedFile] = g0a.MaskText(dir, err.Error())
	}
	return NG15Lost(r, readRestart(dir, r.Unread), ended), nil, nil
}

// NG15Lost judges a call in which Kamailio ends after the offer of ua-a's
// re-INVITE and before ua-b refuses it, so that no transaction is left for
// the refusal, and restarts. ng15-undone holds only if the relay then answers
// ok to the new Kamailio's rollback, or to the offer and answer of its
// restore, sent with the call's claim and epoch: else the relay keeps the
// rejected offer. A rollback or restore from before the new container started
// is the old Kamailio's, which had the transaction, and voids the run.
// ng15-media holds if the UAs hear each other from then on.
func NG15Lost(r Run, s Restart, ended time.Time) []g1.Observation {
	const kase = "ng15"
	_, cs, c := r.setUp(m13Length)
	kam, gate := r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	b, _ := r.Topology.UA(r.B.Name)
	void := r.unread(slices.Concat(restartFiles, []string{endedFile})...)
	if len(void) == 0 {
		if err := restartedOnce(s); err != nil {
			void = append(void, err.Error())
		}
	}
	reqs, _ := requests(r.Bridge, kam, gate, c.ID)
	rollbacks, _ := requests(r.Bridge, kam, gate, rollbackCall+c.ID)
	var refusal sipMessage
	refused := false
	prefix := ""
	if len(cs) > 0 {
		prefix = requestPrefix(c.ID, cs[0])
		refusal, refused = firstSIP(r.Bridge, netip.AddrPortFrom(b.IP, r.Topology.SIPPort), netip.AddrPortFrom(kam, r.Topology.SIPPort), c.ID,
			func(m sipmsg.Message) bool { return m.Status >= 300 && m.CSeqMethod == "INVITE" && m.CSeqNum == cs[0] })
	}
	sent := func(reqs []ngstream.Message, suffix string) []ngstream.Message {
		return slices.DeleteFunc(slices.Clone(reqs), func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return prefix == "" || !strings.HasPrefix(id, prefix) || !strings.HasSuffix(id, suffix)
		})
	}
	if offers := sent(reqs, "-ro"); len(offers) == 0 || !refused || !offers[0].At.Before(s.Deleted) || !ended.Before(refusal.At) {
		void = append(void, "Kamailio did not end between the re-INVITE's offer and ua-b's refusal")
	}
	undos := [][]ngstream.Message{sent(rollbacks, "-rb"), sent(reqs, "-xo"), sent(reqs, "-xa")}
	if len(void) == 0 {
		started := s.After.Status.ContainerStatuses[container(s.After, "kamailio")].State.Running.StartedAt.Time
		if slices.ContainsFunc(slices.Concat(undos...), func(q ngstream.Message) bool { return started.After(q.At) }) {
			void = append(void, "Kamailio sent a rollback or restore before its new container started")
		}
	}

	var fails, missing, voids []string
	if c.Lost != "" {
		voids = append(voids, c.Lost)
	}
	var done [3]time.Time // the relay's ok to the rollback, and to the restore's offer and answer
	for i, qs := range undos {
		for _, q := range qs {
			for _, key := range []string{"dra-claim-uid", "dra-relay-epoch"} {
				if got := ngString(q, key); got != c.Keys[key] {
					fails = append(fails, fmt.Sprintf("the %s %s has %s %q, the call's offer %q", ngString(q, "command"), ngString(q, "dra-request-id"), key, got, c.Keys[key]))
				}
			}
			if slices.Contains(ngResults(q, r.Bridge, gate), "ok") {
				done[i] = q.At
			}
		}
	}
	undone := done[0]
	if undone.IsZero() && !done[1].IsZero() {
		undone = done[2]
	}
	if undone.IsZero() {
		missing = append(missing, "the relay keeps the rejected offer: it answered ok to no rollback and to no whole restore")
	}
	block, blockVoids := r.kept(c)
	media, mediaVoids := r.heardAfter(undone)
	return []g1.Observation{
		judged(kase+"-undone", fails, missing, slices.Concat(void, voids)),
		g1.NewObservation(kase+"-media", media, mediaVoids),
		g1.NewObservation(kase+"-block", block, blockVoids),
		g1.NewObservation(kase+"-restart", nil, void),
	}
}

// heardAfter returns why r's UAs did not hear each other from a second after
// at, by the bridge capture's clock, to a second before ua-a hung up or was
// stopped.
func (r Run) heardAfter(at time.Time) (fails, voids []string) {
	a, _ := r.Topology.UA(r.A.Name)
	bye, ok := firstSIP(r.Bridge, netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort), r.callID(), requestOf("BYE"))
	if at.IsZero() || !ok {
		return nil, append(r.own(), "the bridge capture does not show when the media is due")
	}
	end := bye.At
	if stop := r.A.Stopped; !stop.IsZero() && stop.Before(end) {
		end = stop
	}
	length := r.lasted(end)
	r = r.untilStop(length)
	t0, _, c := r.setUp(length)
	w, voids := r.span(c, t0, length)
	if r.own() != nil {
		return nil, voids
	}
	from := at.Add(time.Second + r.Clock)
	for _, p := range []*window{&w.a, &w.b, &w.bridge} {
		if p.from.Before(from) {
			p.from = from
		}
	}
	fails, more, _ := r.media(c, w)
	return fails, append(voids, more...)
}
