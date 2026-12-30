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
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RolledBackJudgments are g2.Judgments of r, the formal run of M19's or
// NG15's dtls in call, with path-rollback.
func RolledBackJudgments(dir, call string, r runjson.Run) ([]runjson.Judgment, []runjson.File, error) {
	js, files, err := g2.Judgments(dir, call, r.Start, r.End)
	if err != nil {
		return nil, nil, err
	}
	o, relay := readRefused(dir, call, r)
	r.Files = slices.Concat(r.Files, files)
	return append(js, g2.Observed(o, "path", r, "bridge-pcap", "g2-relayepoch", runjson.ID("g2-"+relay+"-log"))), files, nil
}

// readRefused is refusedOnce of the run r in call, and the call's relay.
func readRefused(dir, call string, r runjson.Run) (g1.Observation, string) {
	var t topology.Topology
	err := g2.ReadJSON(call, "topology.json", &t)
	udps, _, rerr := capture.ReadUDP(filepath.Join(call, "capture", "bridge.pcap"))
	var relay topology.Relay
	var offer map[string]string
	if err = errors.Join(err, rerr); err == nil {
		relay, offer, err = g0a.ChosenRelay(udps, t, g2.PathCall)
	}
	if err != nil {
		return g1.NewObservation("path-rollback", nil, []string{g0a.MaskText(dir, err.Error())}), relay.Name
	}
	// Without the epoch or the log RelayLog voids what has not failed.
	var re v1alpha1.RelayEpoch
	_ = g2.ReadJSON(dir, "relayepoch.json", &re)
	log, _ := os.ReadFile(filepath.Join(dir, "summary", "relay-"+relay.Name+".log"))
	// A pause of the media is no loss of the capture here.
	whole := slices.ContainsFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool {
		return h.Capture == "bridge" && h.Ready.OK && h.Stop.OK && h.Drops.OK
	})
	return refusedOnce(udps, t, relay, offer["call-id"], re.Spec.Epoch, RelayLog{Log: string(log)}, whole), relay.Name
}

// refusedOnce judges that ua-b refused the one re-INVITE of call id and ua-a
// got the refusal, and as M19 that the relay rolled its offer back and that
// Kamailio restored nothing. What udps, the bridge capture, lacks fails only
// if it is whole, and a call without a re-INVITE is void.
func refusedOnce(udps []capture.UDP, t topology.Topology, relay topology.Relay, id, epoch string, log RelayLog, whole bool) g1.Observation {
	lines := func(ua string) []SIPLine {
		return Run{Topology: t, Bridge: udps, A: UA{Name: ua}}.onBridge(id)
	}
	a, b := lines(g2.PathCall.Caller), lines(g2.PathCall.Callee)
	var cs []uint32
	if len(a) > 0 {
		cs = reinvites(a, a[0].CSeq)
	}
	var fails, missing []string
	if len(cs) > 1 {
		fails = append(fails, fmt.Sprintf("ua-a sent %d re-INVITEs, want one", len(cs)))
	}
	for _, c := range cs {
		for _, end := range []struct {
			what string
			got  SIPLine
		}{{"ua-b sent", final(b, true, c)}, {"ua-a got", final(a, false, c)}} {
			switch {
			case end.got.Status == 0:
				missing = append(missing, fmt.Sprintf("%s no final response to re-INVITE %d", end.what, c))
			case end.got.Status < 300:
				fails = append(fails, fmt.Sprintf("%s %d to re-INVITE %d", end.what, end.got.Status, c))
			}
		}
	}
	kam, gate := t.Kamailio.IP, netip.AddrPortFrom(relay.IP, relay.NGPort)
	reqs, err := requests(udps, kam, gate, id)
	rollbacks, _ := requests(udps, kam, gate, rollbackCall+id)
	reqs = append(reqs, rollbacks...)
	slices.SortStableFunc(reqs, func(x, y ngstream.Message) int { return x.At.Compare(y.At) })
	ng, lacks, _ := rolledBack(reqs, id, cs, nil)
	logged, unlogged, voids, _ := log.rollbacks(id, epoch, cs, "1")
	fails, missing = slices.Concat(fails, ng, logged), append(missing, lacks...)
	if len(voids) > 0 {
		voids = append(voids, unlogged...)
	} else {
		fails = append(fails, unlogged...)
	}
	if err != nil {
		voids = append(voids, "the bridge capture: "+err.Error())
	}
	if err != nil || !whole {
		return g1.NewObservation("path-rollback", fails, append(voids, missing...))
	}
	return g1.NewObservation("path-rollback", append(fails, missing...), voids)
}
