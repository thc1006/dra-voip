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

package m05

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Judge judges an M05 run from the files its driver left in dir, the
// preconditions first. R's files are named as in a gate fault run:
// fault-hits.log, hold.log, r-epoch, relay-R.log, relay-pod.json,
// backend.pcap, ng.journal, commit, leaked-faults and image/. The others
// are bridge.pcap, kamailio.log, trigger.log, topology.json, gates.json
// (each relay's gate by relay), relayepoch.json (R's),
// relayepochs-watch.json, blockquarantines.json and node-events.jsonl
// (R's node).
func Judge(dir string) ([]g1.Observation, error) {
	path := func(name string) string { return filepath.Join(dir, name) }
	var t topology.Topology
	var gates map[string]netip.AddrPort
	var re v1alpha1.RelayEpoch
	var bqs v1alpha1.BlockQuarantineList
	var pod corev1.Pod
	err := errors.Join(g2.ReadJSON(dir, "topology.json", &t), g2.ReadJSON(dir, "gates.json", &gates), g2.ReadJSON(dir, "relayepoch.json", &re),
		g2.ReadJSON(dir, "blockquarantines.json", &bqs), g2.ReadJSON(dir, "relay-pod.json", &pod))
	read := func(name string) []byte {
		b, rerr := os.ReadFile(path(name))
		err = errors.Join(err, rerr)
		return b
	}
	relayLog, kamailioLog, watch := read("relay-R.log"), read("kamailio.log"), read("relayepochs-watch.json")
	hits, herr := gatefault.ReadHits(path("fault-hits.log"))
	hold, oerr := gatefault.ReadHold(path("hold.log"))
	trigger, terr := gatefault.ReadHold(path("trigger.log"))
	epoch, eerr := gatefault.ReadLine(path("r-epoch"))
	records, cut := g2.WholeJournal(path("ng.journal"))
	record, nerr := g2.NodeRecord(path("node-events.jsonl"))
	if err := errors.Join(err, herr, oerr, terr, eerr, nerr); err != nil {
		return nil, err
	}
	closed, err := gatefault.ReadClosed(relayLog, epoch)
	if err != nil {
		return nil, err
	}
	l := gatefault.Late{Hold: hold, Closed: closed, Drained: gatefault.DrainedAt(relayLog, epoch), Journal: records, JournalCut: cut}
	var st capture.Stats
	l.Gate, st, l.GateErr = capture.ReadUDP(path("bridge.pcap"))
	if l.GateErr == nil && st.IncompleteTail {
		l.GateErr = errors.New("bridge.pcap ends inside a record")
	}
	l.Backend, l.BackendErr = gatefault.ReadBackend(dir)
	var voids []string
	for _, err := range []error{l.GateErr, l.BackendErr} {
		if err != nil {
			voids = append(voids, "captures: "+err.Error())
		}
	}
	cs, err := calls(l.Gate, t, gates)
	if err != nil {
		return nil, err
	}
	if ids := cs["c3"].ids; len(ids) > 0 {
		l.X = ids[len(ids)-1]
	}
	seal, ordered := journal.Sealed(path("ng.journal"))
	if _, err := journal.Records(path("ng.journal")); err != nil || !g2.ReadToEnd(records, cut) {
		ordered = nil // cut voids m05-drain
		if i := slices.IndexFunc(records, func(r journal.Record) bool { return r.Kind == journal.Seal }); i >= 0 {
			seal = records[i]
		}
	}
	if ordered == nil {
		ordered = g2.Ordered(re, seal, relayLog, record, watch)
	}
	td, sched := closed.At, steps(trigger)
	missed2, late2 := timeC2(cs["c2"], td)
	missed3, late3 := timeC3(cs["c3"], hold, td)
	missed5, late5 := timeC5(cs["c5"], td)
	obs := []g1.Observation{
		gatefault.Precondition(hits, fault.GateRequestRead+" pause"), g1.NewObservation("m05-captures-precondition", nil, voids),
		schedule(sched), stall(kamailioLog, gates["R"]), placement(records, cut, cs),
		refusedN1(cs["n1"], records, cut, l.Backend), dialog(cs["c1"], td, records, cut, backendOf(l.Backend, cs["c1"].ids)),
		timed(answered(cs["c2"], td, records, cut, backendOf(l.Backend, cs["c2"].ids)), missed2, late2),
		timed(gatefault.Refused("m05-c3-refused", l), missed3, late3),
		gatefault.Barrier("m05-barrier", l, slices.Concat(cs["c1"].ids, cs["c2"].ids)...),
		timed(dropped(cs["c5"], relayLog, epoch), missed5, late5),
		drain(cut, g2.Drained(re, record, bqs.Items), ordered),
	}
	common, err := gatefault.Common(dir, gatefault.Installed(pod))
	if err != nil {
		return nil, err
	}
	return append(obs, common...), nil
}
