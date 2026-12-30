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

package x04

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// noCall voids the checks of M12 that need the Call-ID of the new relay's
// call.
const noCall = "handover.json names no call"

// JudgeM12 judges the run of M12 in dir. handover.json names the block of
// the handover, the Claim UID of the relay that took it, that relay's
// call, if the driver came that far, and the old relay's Claim UID and
// epoch. node-worker-a-POD.log are the logs of dra-voip-node's Pods on
// worker-a, journal-worker-a-CLAIM.ng.journal is the new relay's journal,
// and replies.jsonl ngsend's record of the replay, with its exit status in
// replay.exit. x04-topology and x04-order judge the handover, as in X04.
// endpointownerships.json and labcap's capture of worker-a,
// capture/relay-worker-a.pcap, give what the block's gates sent RTPengine,
// and with the bridge capture whether the replay went to the block's gate.
// callUnaffected reads the bridge capture, steps.txt,
// watch-relayepochs.json and watch-pods-voip-ns2.json. callHeard reads
// what the UAs of call c recorded, with heartbeat.txt, and callGaps their
// packet logs, with the bridge capture and clocks.txt.
// With missed.txt, x04-missed says what the driver missed, also when
// handover.json lacks a name that the other rows need. x04-order is judged
// then too, as far as it can be, and a fail of it stands.
func JudgeM12(dir string) ([]g1.Observation, error) {
	topology := Topology(dir)
	missed := missedRow(dir, topology)
	unnamed := func(order g1.Observation, err error) ([]g1.Observation, error) {
		if missed == nil && order.Result != "fail" {
			return nil, err
		}
		return append([]g1.Observation{topology, order}, missed...), nil
	}
	h, call, err := readHandover(dir)
	if err != nil {
		return unnamed(unnamedOrder(dir, h, err), err)
	}
	// What was read before an error is judged beside its void.
	replayed, err := readReplays(filepath.Join(dir, "replies.jsonl"))
	var cut []string
	if err != nil {
		cut = append(cut, g0a.MaskText(dir, err.Error()))
	}
	records, err := g2.WholeJournal(filepath.Join(dir, "journal-worker-a-"+h.New+".ng.journal"))
	own := call
	if call == "" {
		var ids []string
		for _, r := range records {
			ids = append(ids, r.CallID)
		}
		own = notReplayed(ids, replayed)
	}
	jf, jv := ownCall(records, err, own)
	if call == "" {
		jv = append(jv, noCall)
	}
	// A record that parses can still lack the last requests.
	exit, err := os.ReadFile(filepath.Join(dir, "replay.exit"))
	if s := strings.TrimSpace(string(exit)); err != nil {
		cut = append(cut, g0a.MaskText(dir, err.Error()))
	} else if s != "0" {
		cut = append(cut, fmt.Sprintf("the exit status of the replay is %q, not 0", s))
	}
	if h.Old == "" || h.OldEpoch == "" {
		return unnamed(Order(h), errNoA)
	}
	return append([]g1.Observation{topology, Order(h), g1.NewObservation("m12-journal-clean", jf, jv),
		replaySent(dir, h.Block, replayed, cut), replayRefused(replayed, cut, h.Old, h.OldEpoch), backendClean(dir, h.Block, call, h.OldEpoch, replayed),
		callUnaffected(dir, h, call, replayed, cut), callHeard(dir), callGaps(dir, call)}, missed...), nil
}

// replay is a request of relay A that ngsend sent again, and the reply it
// got, empty when none came.
type replay struct{ Sent, Reply []byte }

// readReplays reads ngsend's record at path, none if it does not exist. It
// leaves out a line that does not parse and returns the first one's error.
func readReplays(path string) ([]replay, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []replay
	var bad error
	for line := range bytes.Lines(b) {
		var r replay
		if err := json.Unmarshal(line, &r); err != nil {
			bad = cmp.Or(bad, fmt.Errorf("replies.jsonl: %w", err))
			continue
		}
		rs = append(rs, r)
	}
	return rs, bad
}

// notReplayed returns the first Call-ID of ids that no request of rs has,
// or "". It stands for the call of C's gate when noCall: any other call
// that the gate took is a violation, whichever of the two is C's.
func notReplayed(ids []string, rs []replay) string {
	for _, id := range ids {
		if id != "" && !slices.ContainsFunc(rs, func(r replay) bool { return g2.NGDict(r.Sent)["call-id"] == id }) {
			return id
		}
	}
	return ""
}

// replaySent judges m12-replay-sent: void unless an offer, an answer and a
// delete each got a reply, as ngsend records a request also when its write
// failed, and without a reply the gate was not shown tried, and unless the
// bridge capture shows each request go to block's gate from the replay row
// on. Another gate refuses A's requests in the same words. cut says why rs
// may not be all, as below.
func replaySent(dir, block string, rs []replay, cut []string) g1.Observation {
	voids := slices.Clone(cut)
	if err := sentToGate(dir, block, rs); err != nil {
		voids = append(voids, fmt.Sprintf("the replay is not shown at %s's gate: %v", block, g0a.MaskText(dir, err.Error())))
	}
	for _, cmd := range []string{"offer", "answer", "delete"} {
		if !slices.ContainsFunc(rs, func(r replay) bool { return len(r.Reply) > 0 && g2.NGDict(r.Sent)["command"] == cmd }) {
			voids = append(voids, fmt.Sprintf("replies.jsonl records no %s with a reply", cmd))
		}
	}
	return g1.NewObservation("m12-replay-sent", nil, voids)
}

// sentToGate is an error unless the bridge capture shows each of rs sent to
// block's gate from the start of the replay row on: A's first sending of
// them came before.
func sentToGate(dir, block string, rs []replay) error {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return err
	}
	b, err := g2.BlockOf(eos.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block}})
	if err != nil {
		return err
	}
	gate := fmt.Sprintf("%s:%d", b.GateIngress.BindIP, b.GateIngress.Port)
	in, err := replayTime(dir)
	if in.From.IsZero() {
		return err
	}
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	for i, r := range rs {
		if !slices.ContainsFunc(udps, func(u capture.UDP) bool {
			return !u.At.Before(in.From) && u.Dst.String() == gate && bytes.Equal(u.Payload, r.Sent)
		}) {
			return errors.Join(err, fmt.Errorf("the bridge capture has no request %d to %s", i+1, gate))
		}
	}
	return nil
}

// replayRefused judges m12-refused: the gate refused each request for its
// claim and epoch, A's. Any other reply fails it, and a request without a
// reply, or none at all, voids it.
func replayRefused(rs []replay, cut []string, claim, epoch string) g1.Observation {
	want := fmt.Sprintf("claim %s, epoch %s not this gate's", claim, epoch)
	var fails []string
	voids := slices.Clone(cut)
	for i, r := range rs {
		switch {
		case len(r.Reply) == 0:
			voids = append(voids, fmt.Sprintf("request %d got no reply", i+1))
		case g2.ErrorReason(r.Reply) != want:
			fails = append(fails, fmt.Sprintf("request %d got %q, not the error %q", i+1, r.Reply, want))
		}
	}
	if len(rs) == 0 {
		voids = append(voids, "nothing was replayed")
	}
	return g1.NewObservation("m12-refused", fails, voids)
}

// ownCall says why records, a relay's gate journal, do not hold call
// and no other: a fail for other calls, a void when call is set and has
// no record, or for cut, why the records are not the whole journal.
func ownCall(records []journal.Record, cut error, call string) (fails, voids []string) {
	if cut != nil {
		voids = append(voids, cut.Error())
	} else if call != "" && !slices.ContainsFunc(records, func(r journal.Record) bool { return r.CallID == call }) {
		voids = append(voids, fmt.Sprintf("the journal has no record of call %s", call))
	}
	if err := g2.Only(records, call); err != nil {
		fails = append(fails, err.Error())
	}
	return fails, voids
}
