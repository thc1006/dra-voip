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
	"bytes"
	"cmp"
	"errors"
	"fmt"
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
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Judge judges an M05 run from the files its driver left in dir. R's files
// are named as in a gate fault run: fault-hits.log, hold.log, r-epoch,
// relay-R.log, relay-pod.json, backend.pcap, gate.pcap, ng.journal, commit,
// leaked-faults and image/. What R's gate got and sent is read from
// gate.pcap, whose clock is that of hold.log and R's log. The others are
// bridge.pcap, kamailio.log, kamailio.log.whole, trigger.log, topology.json,
// gates.json (each relay's gate by relay), relayepoch.json (R's),
// relayepochs-watch.json, blockquarantines.json and node-events.jsonl (R's
// node). Each capture has its tcpdump's stderr in FILE.stderr. The
// media of c1 and c2 are in rtp.pcap and in the UAs' directories under c1-1
// and c2-1; b's transit bounds apply to them.
func Judge(dir string, b oracle.Batch) ([]g1.Observation, error) {
	path := func(name string) string { return filepath.Join(dir, name) }
	var t topology.Topology
	var gates map[string]netip.AddrPort
	var re v1alpha1.RelayEpoch
	var pod corev1.Pod
	err := errors.Join(g2.ReadJSON(dir, "topology.json", &t), g2.ReadJSON(dir, "gates.json", &gates))
	// Without one of these, m05-files voids the run, and the rest is judged.
	perr := g2.ReadJSON(dir, "relay-pod.json", &pod)
	xerr := g2.ReadJSON(dir, "relayepoch.json", &re)
	relayLog, rerr := os.ReadFile(path("relay-R.log"))
	watch, werr := os.ReadFile(path("relayepochs-watch.json"))
	epoch, eerr := gatefault.ReadLine(path("r-epoch"))
	epoch = cmp.Or(epoch, re.Spec.Epoch)
	kamailioLog, kerr := os.ReadFile(path("kamailio.log"))
	if kerr == nil {
		// The driver leaves this only when the log is of the container that
		// ran before the calls, and was read to its end.
		_, err := os.Stat(path("kamailio.log.whole"))
		if err = cmp.Or(g1.LogCut(kamailioLog), err); err == nil && !bytes.Contains(kamailioLog, []byte("<script>: G2-READY\n")) {
			err = errors.New("no G2-READY line, so its start is missing")
		}
		if err != nil {
			kerr = fmt.Errorf("kamailio.log is not whole: %w", err)
		}
	}
	bqs, qerr := g2.ReadQuarantines(dir)
	if qerr != nil {
		qerr = errors.New(g0a.MaskText(dir, qerr.Error()))
	}
	hold, oerr := gatefault.ReadHold(path("hold.log"))
	trigger, terr := gatefault.ReadHold(path("trigger.log"))
	hits, _ := gatefault.ReadHits(path("fault-hits.log")) // an error voids gatefault-hits
	records, cut := g2.WholeJournal(path("ng.journal"))
	record, nerr := g2.NodeRecord(path("node-events.jsonl"))
	if err != nil {
		return nil, err
	}
	if xerr != nil {
		re = g2.LastSeen(epoch, watch, record)
	}
	closed, err := gatefault.ReadClosed(relayLog, epoch)
	if err != nil {
		return nil, err
	}
	l := gatefault.Late{Hold: hold, Closed: closed, Drained: gatefault.DrainedAt(relayLog, epoch), Journal: records, JournalCut: cut}
	read := func(name string) ([]capture.UDP, error) {
		udps, err := g2.ReadCapture(dir, name, name+".stderr")
		if lost := unseen(udps, t.Kamailio.IP, gates["R"], records); err == nil && lost != nil {
			err = fmt.Errorf("%s %w", name, lost)
		}
		return udps, err
	}
	ofR := func(u capture.UDP) bool { return u.Src == gates["R"] || u.Dst == gates["R"] }
	bridge, berr := read("bridge.pcap")
	gate, gerr := read("gate.pcap")
	l.Gate = slices.DeleteFunc(gate, func(u capture.UDP) bool { return !ofR(u) })
	if l.GateErr = cmp.Or(berr, gerr); berr != nil && gerr != nil {
		l.GateErr = fmt.Errorf("%w; %w", berr, gerr)
	}
	l.Backend, l.BackendErr = gatefault.CountedBackend(dir)
	cs, err := calls(slices.Concat(slices.DeleteFunc(slices.Clone(bridge), ofR), l.Gate), t, gates)
	if err != nil {
		return nil, err
	}
	if !g2.ReadToEnd(records, cut) {
		for name, c := range cs {
			c.taken = answeredOK(c, l.Gate, gates["R"])
			cs[name] = c
		}
	}
	n1 := cs["n1"]
	n1.ids = append(n1.ids, accepted(l, "n1")...)
	if ids := accepted(l, "c3"); len(ids) > 0 {
		l.X = ids[0]
	} else if c3 := cs["c3"]; c3.landed() {
		l.X = c3.ids[len(c3.ids)-1]
	}
	seal, unsealed := journal.Sealed(path("ng.journal"))
	var damaged error
	if cut != nil { // it may name the size alone
		_, damaged = journal.Records(path("ng.journal"))
	}
	if damaged != nil || !g2.ReadToEnd(records, cut) {
		unsealed = nil // cut voids m05-drain
		if i := slices.IndexFunc(records, func(r journal.Record) bool { return r.Kind == journal.Seal }); i >= 0 {
			seal = records[i]
		}
		if slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Terminated }) {
			unsealed = errors.New("a termination is in R's journal")
		}
	}
	ordered, unread := g2.Ordered(re, seal, relayLog, record, watch)
	td, after := closed.At, closed.At
	if td.IsZero() {
		// The driver wrote this once it saw admission closed in R's log.
		after, _ = gatefault.At(trigger, "trigger 7")
		_, hit := gatefault.At(hold, "hit "+fault.GateRequestRead)
		if released, _ := gatefault.At(hold, "released "+fault.GateRequestRead); hit && after.Before(released) {
			l.Closed.At = after
		}
	}
	lost, c2 := l.GateErr != nil, cs["c2"].ids
	// Compared with what Kamailio sent R2, which the bridge capture has.
	n, reqs := timeouts(kamailioLog, gates["R"]), unansweredBy(gates["R"], bridge)
	gave := firstGiveUp(n, reqs)
	if kerr != nil { // each request that R left unanswered may be a time-out
		if gave = firstGiveUp(max(n, len(reqs)), reqs); l.GateErr != nil {
			gave = giveUp{yes: true}
		}
	}
	givenUp := map[string][]unanswered{}
	for _, relay := range []string{"R", "R2"} {
		if kerr != nil || timeouts(kamailioLog, gates[relay]) > 0 {
			givenUp[relay] = unansweredBy(gates[relay], bridge)
		}
	}
	cleaned := g2.Moved(re, record, "Draining", "Cleaning")
	// The gate seals the journal after an answer of RTPengine, and the node
	// cleans the block once it has seen the seal. A journal that is not
	// whole may have lost its seal.
	drained := unsealed == nil || !cleaned.IsZero()
	var waited []string
	for _, name := range []string{"c1", "c2", "c3", "c4", "c5"} {
		waited = append(waited, owed(cs[name], l, gates["R"])...)
	}
	// The driver takes node-events.jsonl from node.log, so a cut there is one here.
	nodeLog, lerr := os.ReadFile(path("node.log"))
	ended, nerr := g2.DrainedIn(nodeLog, cmp.Or(nerr, lerr), re, record, bqs)
	void := errors.Join(unread, qerr, g2.Ended(re, watch))
	if nerr != nil {
		void = errors.Join(void, errors.New("the events of R's node are not whole"))
	}
	if xerr != nil {
		void = errors.Join(void, errors.New("no relayepoch.json says how R ended"))
		ended = misdrained(re, record, bqs, records, l.Drained, nil)
	}
	ended = errors.Join(unsealed, ended)
	if err := unended(trigger, l, waited); ended != nil && err != nil {
		void, ended = errors.Join(void, err, ended), misdrained(re, record, bqs, records, l.Drained, unsealed)
	}
	atGate := l // for the rows that judge by gate.pcap alone
	atGate.GateErr = gerr
	obs := []g1.Observation{
		gatefault.Hits(dir, replyHeld, fault.GateRequestRead+" pause", fault.GateOwnDeleteHeld+" hold"), captures(l), schedule(steps(trigger), cs, records, after, lost),
		files(dir, perr, xerr, rerr, werr, eerr, oerr, terr, kerr, qerr, nerr), stall(n, reqs, l, kerr), placement(cs, l, gates["R"]), cutoff(hold, td), refusedN1(n1, after, records, cut, l.Backend, bridge, berr, givenUp), dialog(cs["c1"], after, gave, l),
		callMedia(dir, t, "c1", c1UAs, bridge, berr, cs["c1"].ids, b), answered(cs["c2"], after, gave, l),
		callMedia(dir, t, "c2", c2UAs, bridge, berr, cs["c2"].on(records).ids, b), journaled(l, gates["R"]),
		gatefault.UntilDelete("m05-kept", l, c2...), gatefault.Refused("m05-c3-refused", atGate), unsettled(cs["c4"], l, gates["R"], slices.Contains(hits, replyHeld)),
		gatefault.Barrier("m05-barrier", atGate, waited...), dropped(cs["c5"].on(records), relayLog, epoch, drained),
		drain(errors.Join(cut, void), ended, ordered, served(cs, records, cleaned), g2.PhaseQuarantined(re, watch)),
	}
	common, err := gatefault.Common(dir, gatefault.Installed(pod))
	if err != nil {
		return nil, err
	}
	return append(obs, common...), nil
}
