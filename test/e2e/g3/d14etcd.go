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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// etcdPoints are D14's variants that restore etcd and the worker to the
// same cut, and the fault point relay-1's Prepare pauses at there. With
// etcd-disk nothing pauses.
var etcdPoints = map[string]string{
	"etcd-disk":                   "",
	"etcd-memory-after-witness":   fault.PrepareAfterWitness,
	"etcd-memory-after-base-read": fault.PrepareAfterBaseRead,
	"etcd-memory-after-cas":       fault.PrepareAfterCAS,
}

// EtcdBack is what a variant of D14 that restores etcd too saw: the
// worker's part, the steps on etcd, the record at the cut and as read
// after the restore, relay-1's block, Target, the versions of the record and
// of the worker's slices that watches saw from before the worker's revert on
// (Whole when both ran throughout), and the BlockQuarantines before the
// revert and at the end.
type EtcdBack struct {
	Reverted
	EtcdSnapshot, EtcdRestore labctl.EtcdStep
	Copy, Restored            v1alpha1.EndpointOwnership
	Node, Target              string
	Records                   []v1alpha1.EndpointOwnership
	Slices                    []resourceapi.ResourceSlice
	Whole                     bool
	Quarantines               QuarantineLists
}

// restored reports whether etcd and then the worker went back to their
// snapshots.
func (b EtcdBack) restored() bool {
	want := "running"
	if b.Point == "" {
		want = "shutoff"
	}
	return b.Snapshot.State == want && b.Revert.Op == "revert" && b.Revert.Name == b.Snapshot.Name &&
		b.EtcdRestore.Op == "restore" && b.EtcdRestore.Name == b.EtcdSnapshot.Name && len(b.EtcdSnapshot.Snapshot) > 0 &&
		bytes.Equal(b.EtcdRestore.Snapshot, b.EtcdSnapshot.Snapshot) && !b.Revert.Started.Before(b.EtcdRestore.Ended)
}

// EtcdPrecondition judges d14-precondition: the paused Prepare hit its
// point, etcd and then the worker went back to their snapshots, the record
// then was the one of the cut, it had moved on in between, and relay-1,
// the only relay, had a call from before the restore of etcd that did not
// end before the revert. A call whose end was not seen is taken as still on.
func EtcdPrecondition(b EtcdBack) g1.Observation {
	var voids []string
	if b.Point != "" && !b.paused() {
		voids = append(voids, "fault point "+b.Point+" was not hit before the snapshot")
	}
	if !b.restored() {
		voids = append(voids, "etcd and then the worker did not both go back to their snapshots")
	}
	if b.Copy.UID == "" || b.Restored.UID != b.Copy.UID || b.Restored.ResourceVersion != b.Copy.ResourceVersion {
		voids = append(voids, fmt.Sprintf("the record after the restore, %s at resourceVersion %s, is not that of the cut, %s at %s",
			b.Restored.UID, b.Restored.ResourceVersion, b.Copy.UID, b.Copy.ResourceVersion))
	}
	if b.Generations[1] <= b.Generations[0] {
		voids = append(voids, fmt.Sprintf("the record's generation went from %d to %d, not on", b.Generations[0], b.Generations[1]))
	}
	if b.Call.Err != nil {
		return g1.NewObservation("d14-precondition", nil, append(voids, b.Call.Err.Error()))
	}
	if answer, bye := callTimes(b.Call.Run); answer.IsZero() || answer.After(b.EtcdRestore.Started) || !bye.IsZero() && bye.Before(b.Revert.Ended) {
		voids = append(voids, fmt.Sprintf("the call from %s to %s does not reach from the restore at %s to the revert's end at %s", answer, bye, b.EtcdRestore.Started, b.Revert.Ended))
	}
	if len(b.Call.Epochs) != 1 || b.Call.Epochs[0].Spec.ClaimUID != b.Paused {
		voids = append(voids, "relay-1's RelayEpoch was not the only one when the call began")
	}
	return g1.NewObservation("d14-precondition", nil, voids)
}

// witnessReasons are the reasons a witness quarantines a block for.
var witnessReasons = []string{"WitnessDialog", "WitnessMismatch"}

// found returns the reasons of Target's BlockQuarantines from after the
// revert.
func (b EtcdBack) found() []string {
	var out []string
	for _, q := range b.Quarantines.After {
		if q.Spec.Node == b.Node && q.Spec.Block == b.Target && !slices.ContainsFunc(b.Quarantines.Before, func(o v1alpha1.BlockQuarantine) bool { return o.Name == q.Name }) {
			out = append(out, q.Spec.Reason)
		}
	}
	return out
}

// WitnessFinds judges d14-witness: the first witness after the revert
// counts relay-1's call on Target, and Target is Quarantined for it. A
// quarantine for another reason did not come from a witness and voids it.
func WitnessFinds(b EtcdBack) g1.Observation {
	const kind = "d14-witness"
	i := slices.IndexFunc(b.Restored.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == b.Target })
	if i < 0 {
		return g1.NewObservation(kind, nil, []string{"the restored record does not have relay-1's block " + b.Target})
	}
	set := b.Restored.Spec.Blocks[i].KamailioSetID
	i = slices.IndexFunc(b.Records, func(eo v1alpha1.EndpointOwnership) bool {
		n := eo.Status.Witness.Nonce
		return eo.UID == b.Restored.UID && n != "" && n != b.Restored.Status.Witness.Nonce
	})
	if i < 0 {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the watch, whole %t, saw no witness after the revert; quarantines of %s: %q", b.Whole, b.Target, b.found())})
	}
	w := b.Records[i].Status.Witness
	var dialogs int64
	for _, c := range w.Counts {
		if c.SetID == set {
			dialogs += c.Dialogs + c.TerminalOutstanding
		}
	}
	reasons := b.found()
	var fails, voids []string
	switch {
	case dialogs == 0:
		none := fmt.Sprintf("the witness read at %s counts no dialog on set %d of %s, and %d without a set", w.ReadTime, set, b.Target, w.Unattributed)
		answer, bye := callTimes(b.Call.Run)
		read, err := time.Parse(time.RFC3339Nano, w.ReadTime)
		if err != nil || w.Unattributed > 0 || answer.IsZero() || answer.After(read) || !bye.After(read) {
			voids = append(voids, none)
		} else {
			fails = append(fails, none+", during relay-1's call")
		}
	case b.Quarantines.NoAfter != nil:
		voids = append(voids, b.Quarantines.NoAfter.Error())
	case len(reasons) == 0:
		fails = append(fails, fmt.Sprintf("the witness read at %s counts %d dialogs on set %d, and %s has no BlockQuarantine", w.ReadTime, dialogs, set, b.Target))
	case b.Quarantines.NoBefore != nil:
		voids = append(voids, b.Quarantines.NoBefore.Error())
	case !slices.ContainsFunc(reasons, func(r string) bool { return slices.Contains(witnessReasons, r) }):
		voids = append(voids, fmt.Sprintf("%s was Quarantined for %q, not for a witness", b.Target, reasons))
	}
	return g1.NewObservation(kind, fails, voids)
}

// StaysQuarantined judges d14-fail-closed: once Target is Quarantined, it
// takes no other state, and the slices give it no other taint.
func StaysQuarantined(b EtcdBack) g1.Observation {
	const quarantined = "Quarantined"
	var fails, voids []string
	in := false
	for _, e := range b.Record {
		if to := blockState(e, b.Target); to == quarantined {
			in = true
		} else if in && to != "" {
			fails = append(fails, fmt.Sprintf("%s went from Quarantined to %s in event %d", b.Target, to, e.Seq))
		}
	}
	state, in := "", false
	for _, s := range b.Slices {
		for _, d := range s.Spec.Devices {
			if d.Name != b.Target {
				continue
			}
			state = "no taint"
			if len(d.Taints) > 0 {
				state = d.Taints[0].Value
			}
			if in && state != quarantined {
				fails = append(fails, fmt.Sprintf("%s was published with %s after Quarantined, at resourceVersion %s", b.Target, state, s.ResourceVersion))
			}
			in = in || state == quarantined
		}
	}
	switch {
	case !b.Whole || len(b.Slices) == 0:
		voids = append(voids, fmt.Sprintf("the watch of the slices saw %d versions, whole %t", len(b.Slices), b.Whole))
	case b.Quarantines.NoAfter != nil:
		voids = append(voids, b.Quarantines.NoAfter.Error())
	case len(b.found()) == 0:
		voids = append(voids, b.Target+" was not Quarantined")
	case b.Quarantines.NoBefore != nil:
		voids = append(voids, b.Quarantines.NoBefore.Error())
	case !in:
		fails = append(fails, fmt.Sprintf("%s was not published as Quarantined, but last with %q", b.Target, state))
	}
	if b.RecordErr != nil {
		voids = append(voids, b.RecordErr.Error())
	}
	return g1.NewObservation("d14-fail-closed", fails, voids)
}

// blockState returns the state that e, a block-state event, gives block.
func blockState(e events.Event, block string) string {
	var d struct{ Block, To string }
	if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
		return ""
	}
	return d.To
}

// pausedTxn returns the txnID of the first Prepare's CAS in record, or ""
// when that Prepare ended without one.
func pausedTxn(record []events.Event) string {
	for _, e := range record {
		if txn := grantTxn(e); txn != "" || e.Kind == "prepare-result" {
			return txn
		}
	}
	return ""
}

// d14Etcd judges the run of a variant that restores etcd too in dir.
func d14Etcd(dir, variant string) ([]g1.Observation, error) {
	b := EtcdBack{Reverted: Reverted{Variant: strings.TrimPrefix(variant, "etcd-"), Point: etcdPoints[variant], EtcdToo: true}}
	var granted, after v1alpha1.EndpointOwnership
	var claim resourceapi.ResourceClaim
	for name, v := range map[string]any{"snapshot.json": &b.Snapshot, "etcd-snapshot.json": &b.EtcdSnapshot, "etcd-restore.json": &b.EtcdRestore,
		"revert.json": &b.Revert, "eo-copy.json": &b.Copy, "eo-granted.json": &granted, "eo-restored.json": &b.Restored, "eo-after.json": &after,
		"relay-1-claim.json": &claim} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	if len(granted.Spec.Owners) == 0 {
		return nil, errors.New("eo-granted.json: the record has no owner")
	}
	if claim.Status.Allocation == nil || len(claim.Status.Allocation.Devices.Results) != 1 {
		return nil, errors.New("relay-1-claim.json: not one allocated device")
	}
	b.Node, b.Target = granted.Spec.Owners[len(granted.Spec.Owners)-1].NodeName, claim.Status.Allocation.Devices.Results[0].Device
	b.Paused, b.Call, b.Quarantines = string(claim.UID), readRelayCall(dir), readQuarantineLists(dir)
	b.Generations = [2]int64{b.Copy.Status.Generation, granted.Status.Generation}
	var err error
	if b.Records, err = g1.Watched[v1alpha1.EndpointOwnership](filepath.Join(dir, "eo-watch.json")); err != nil {
		return nil, err
	}
	if b.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	b.Whole = err == nil
	_, b.Record, b.RecordErr = nodeLog(dir, "node-after.log")
	if b.RecordErr == nil && len(b.found()) > 0 && !slices.ContainsFunc(b.Record, func(e events.Event) bool { return blockState(e, b.Target) == "Quarantined" }) {
		b.RecordErr = errors.New("node-after.log: " + b.Target + " has a BlockQuarantine but no Quarantined event")
	}

	var grant g1.Observation
	txn := b.Restored.Status.TxnID
	if b.Point == "" {
		boot, unknown := beforeRevert(dir)
		grant = NoGrantBack(b.Record, boot, errors.Join(b.RecordErr, unknown))
	} else {
		hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		b.Hits = strings.Split(string(hits), "\n")
		_, b.Before, b.BeforeErr = nodeLog(dir, "node-before-snapshot.log")
		if b.Variant == "memory-after-base-read" {
			_, first, _ := nodeLog(dir, "node-granted.log")
			b.Txn = pausedTxn(first)
			// The CAS of a Prepare that resumed too late is not sent.
			if after.Status.TxnID != txn {
				txn = b.Txn
			}
		}
		grant = NoNewGrant(b.Reverted)
	}
	rows := []g1.Observation{WitnessFinds(b), newTxn(grant, txn, after.Status.TxnID), StaysQuarantined(b)}
	sure := rows
	if !b.restored() {
		// A worker whose state is not older may rightly be granted a block.
		sure = []g1.Observation{rows[0], rows[2]}
	}
	return append([]g1.Observation{besideFail(EtcdPrecondition(b), "d14-setup", sure)}, rows...), nil
}
