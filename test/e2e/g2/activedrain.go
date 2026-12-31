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

package g2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// ActiveCall is call A of the active-drain case, which runs while its
// relay drains; NewCall is call B, placed during that drain.
var (
	ActiveCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 120 * time.Second}
	NewCall    = g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 10 * time.Second}
)

// ActiveDrain judges a run of the active-drain case from dir, which
// activedrain.sh filled: call A in dir/call-a through the relay of
// relayepoch.json, drained while A ran, and the calls B in dir/call-b*,
// placed during the drain. A file it cannot read makes fail one of the
// setup. void is set when the watch of the RelayEpochs or the relay's log
// stops before the relay's end, which relayepoch.json has to show. A call that
// the draining relay refused was offered to it, and fails the run.
func ActiveDrain(dir string) (fail, void error) {
	var eos v1alpha1.EndpointOwnershipList
	var before, a, other v1alpha1.RelayEpoch
	var during, after v1alpha1.RelayEpochList
	var pods corev1.PodList
	bqs, qerr := ReadQuarantines(dir)
	err := errors.Join(ReadJSON(dir, "endpointownerships.json", &eos), ReadJSON(dir, "relayepoch-before.json", &before),
		ReadJSON(dir, "relayepoch.json", &a), ReadJSON(dir, "relayepoch-other.json", &other),
		ReadJSON(dir, "relayepochs-during.json", &during), ReadJSON(dir, "relayepochs.json", &after),
		qerr, ReadJSON(dir, "during.json", &pods))
	file := func(name string) []byte {
		b, ferr := os.ReadFile(filepath.Join(dir, name))
		err = errors.Join(err, ferr)
		return b
	}
	callerA, calleeA := file("call-a/ua-a/out/pjsua.log"), file("call-a/ua-b/out/pjsua.log")
	relayLog, watch, boots, snap := file("summary/relay-drained.log"), file("relayepochs-watch.json"), file("boot-ids.txt"), file("during-time.txt")
	counts, cerr := ReadCounts(file("counts.txt"))
	record, rerr := NodeRecord(filepath.Join(dir, "summary", "node-"+a.Spec.Node+"-events.jsonl"))
	drained, jerr := WholeJournal(filepath.Join(dir, "ng.journal"))
	others, oerr := WholeJournal(filepath.Join(dir, "ng-other.journal"))
	ns, nerr := strconv.ParseInt(string(bytes.TrimSpace(snap)), 10, 64)
	bs, _ := filepath.Glob(filepath.Join(dir, "call-b*"))
	if len(bs) == 0 {
		err = errors.Join(err, errors.New("no call B"))
	}
	if err := errors.Join(err, cerr, rerr, jerr, oerr, nerr); err != nil {
		return fmt.Errorf("setup: %w", err), nil
	}
	block, err := BlockOf(eos.Items, a)
	otherBlock, oerr := BlockOf(eos.Items, other)
	if err := errors.Join(err, oerr); err != nil {
		return fmt.Errorf("setup: %w", err), nil
	}
	d, ok := wentTo(record, a, "Draining")
	if !ok {
		return fmt.Errorf("block %s of epoch %s never went to Draining", a.Spec.Block, a.Spec.Epoch), nil
	}
	errs := []error{Drawn(eos.Items), sameBoot(boots), Kept(before, during.Items, a)}
	sides, serr := ReadSides(bytes.NewReader(callerA), bytes.NewReader(calleeA))
	if serr == nil {
		errs = append(errs, InBlock("ua-a", sides.Caller, block), InBlock("ua-b", sides.Callee, block),
			Offered(drained, a.Spec.Epoch, sides.CallID), Only(drained, sides.CallID))
	}
	bye, berr := SentAt(callerA, d, "BYE")
	errs = append(errs, serr, berr, Heard(filepath.Join(dir, "call-a"), topology.G0a(), ActiveCall),
		Steady(filepath.Join(dir, "call-a"), topology.G0a(), ActiveCall, d), Counted(counts, d))
	for _, b := range bs {
		errs = append(errs, placed(b, d, bye, otherBlock, others))
	}
	if drainRefusal.Match(relayLog) {
		errs = append(errs, errors.New("the draining relay got an offer and refused it"))
	}
	if at := time.Unix(0, ns); berr == nil && !at.Before(bye) {
		errs = append(errs, fmt.Errorf("the snapshot of the waiting relay at %s came after call A's BYE at %s",
			at.UTC().Format(time.TimeOnly), bye.Format(time.TimeOnly)))
	}
	errs = append(errs, waiting(pods.Items, "relay-4"))
	i := slices.IndexFunc(after.Items, func(re v1alpha1.RelayEpoch) bool {
		return re.Spec.Block == a.Spec.Block && re.Spec.ClaimUID != a.Spec.ClaimUID
	})
	if i < 0 {
		errs = append(errs, fmt.Errorf("no RelayEpoch of block %s after epoch %s", a.Spec.Block, a.Spec.Epoch))
	} else {
		errs = append(errs, Reused(record, a, after.Items[i], Settled(counts)))
	}
	void = Ended(a, watch)
	if seal, err := journal.Sealed(filepath.Join(dir, "ng.journal")); err != nil {
		errs = append(errs, fmt.Errorf("the drained relay's journal: %w", err))
	} else {
		wrong, unread := Ordered(a, seal, relayLog, record, watch)
		errs, void = append(errs, wrong), errors.Join(void, unread)
	}
	return errors.Join(append(errs, Drained(a, record, bqs), PhaseQuarantined(a, watch))...), void
}

// wentTo returns when record moved the block of a's epoch to state, the
// first time after the epoch was ready.
func wentTo(record []events.Event, a v1alpha1.RelayEpoch, state string) (time.Time, bool) {
	ready := false
	for _, e := range record {
		var d struct{ Epoch, Block, To string }
		if json.Unmarshal(e.Data, &d) != nil || d.Block != a.Spec.Block {
			continue
		}
		ready = ready || e.Kind == "epoch-ready" && d.Epoch == a.Spec.Epoch
		if ready && e.Kind == "block-state" && d.To == state {
			return time.Unix(0, e.Realtime).UTC(), true
		}
	}
	return time.Time{}, false
}

// placed returns an error unless the call B in dir, placed after the
// drain at d and before bye, went to the relay of block b, whose journal
// records holds its offer, and each side heard the other.
func placed(dir string, d, bye time.Time, b v1alpha1.BlockEntry, records []journal.Record) error {
	name := filepath.Base(dir)
	caller, err := os.ReadFile(filepath.Join(dir, NewCall.Caller, "out/pjsua.log"))
	callee, cerr := os.ReadFile(filepath.Join(dir, NewCall.Callee, "out/pjsua.log"))
	if err := errors.Join(err, cerr); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	sides, err := ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	errs := []error{InBlock(NewCall.Caller, sides.Caller, b), InBlock(NewCall.Callee, sides.Callee, b),
		OfferedUnsealed(records, sides.CallID), Heard(dir, topology.G0a(), NewCall)}
	if at, err := SentAt(caller, d, "INVITE"); err != nil || at.Before(d) || at.After(bye) {
		errs = append(errs, fmt.Errorf("its INVITE at %s, %v, is not between the drain at %s and call A's BYE at %s",
			at.Format(time.TimeOnly), err, d.Format(time.TimeOnly), bye.Format(time.TimeOnly)))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
