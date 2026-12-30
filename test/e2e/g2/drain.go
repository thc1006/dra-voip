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
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Drained returns an error unless the relay of re ended in a planned
// drain: re is Ended for PlannedEnd, record, the events of its node,
// moves its block from Draining to Cleaning, then to Cooling and
// Available after re's epoch-ready, and neither record from there on nor
// quarantines quarantine the block.
func Drained(re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine) error {
	wrong, missing := drain(re, record, quarantines)
	return errors.Join(append(wrong, missing...)...)
}

// DrainedIn is Drained for a record from log, what kubectl logs printed of
// the node's Pod, or that could not be read for err. When the log is not
// whole or lacks re's epoch-ready, unseen says so, and failed has only what
// shows that the drain went wrong.
func DrainedIn(log []byte, err error, re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine) (failed, unseen error) {
	wrong, missing := drain(re, record, quarantines)
	if err = cmp.Or(err, g1.LogCut(log)); err == nil && readyAt(re, record) >= 0 {
		return errors.Join(append(wrong, missing...)...), nil
	}
	if err == nil {
		err = errors.Join(missing...)
	}
	return errors.Join(wrong...), fmt.Errorf("the log of node %s: %w", re.Spec.Node, err)
}

// drainedBy is DrainedIn with unseen as an unseenError if nothing failed.
func drainedBy(log []byte, err error, re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine) error {
	failed, unseen := DrainedIn(log, err, re, record, quarantines)
	if failed == nil && unseen != nil {
		return unseenError{unseen}
	}
	return failed
}

// readyAt is the place in record of the epoch-ready of re's epoch, or -1.
func readyAt(re v1alpha1.RelayEpoch, record []events.Event) int {
	return slices.IndexFunc(record, func(e events.Event) bool {
		var d struct{ Epoch string }
		return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == re.Spec.Epoch
	})
}

// drain returns what shows that the relay of re did not end in a planned
// drain, and which steps of one record lacks.
func drain(re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine) (wrong, missing []error) {
	// dra-voip-node writes an end reason only with Ended.
	if s := re.Status.Node; s.EndReason != "PlannedEnd" {
		wrong = append(wrong, fmt.Errorf("RelayEpoch %s is %q for %q, want Ended for PlannedEnd", re.Name, s.Phase, s.EndReason))
	}
	block := re.Spec.Block
	// The record may hold an earlier relay's drain of the same block.
	var after []events.Event
	if i := readyAt(re, record); i >= 0 {
		after = record[i+1:]
	} else {
		missing = append(missing, fmt.Errorf("no epoch-ready of epoch %s in the record", re.Spec.Epoch))
	}
	var moves []string // after the block went to Draining
	draining := false
	for _, e := range after {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if d.To == "Quarantined" {
			wrong = append(wrong, fmt.Errorf("block %s went from %s to Quarantined", block, d.From))
		}
		if draining {
			moves = append(moves, d.From+" to "+d.To)
		}
		draining = draining || d.To == "Draining"
	}
	want := []string{"Draining to Cleaning", "Cleaning to Cooling", "Cooling to Available"}
	switch n := min(len(moves), len(want)); {
	case !draining:
		missing = append(missing, fmt.Errorf("block %s never went to Draining", block))
	case !slices.Equal(moves[:n], want[:n]) || n < len(want):
		err := fmt.Errorf("block %s went %q after Draining, want %q", block, moves, want)
		if leaves(moves[:n], want) {
			wrong = append(wrong, err)
		} else {
			missing = append(missing, err)
		}
	}
	return append(wrong, quarantinesOf(block, quarantines)...), missing
}

// quarantinesOf returns an error for each of quarantines that names block.
func quarantinesOf(block string, quarantines []v1alpha1.BlockQuarantine) []error {
	var errs []error
	for _, q := range quarantines {
		if q.Spec.Block == block {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s names block %s for %s", q.Name, block, q.Spec.Reason))
		}
	}
	return errs
}

// leaves reports whether the first of moves that is not want's starts where
// want's does. If it does not, or moves only stop early, record may have
// lost a move.
func leaves(moves, want []string) bool {
	for i, m := range moves {
		if m != want[i] {
			from, _, _ := strings.Cut(want[i], " to ")
			return strings.HasPrefix(m, from+" to ")
		}
	}
	return false
}

// Quarantined returns an error unless the relay of re ended unplanned, re
// being Ended for UnplannedEnd, and a BlockQuarantine of re's node holds
// its block for that reason.
func Quarantined(re v1alpha1.RelayEpoch, quarantines []v1alpha1.BlockQuarantine) error {
	return quarantinedFor("UnplannedEnd", re, quarantines)
}

// quarantinedFor is Quarantined for an end and a quarantine for reason.
func quarantinedFor(reason string, re v1alpha1.RelayEpoch, quarantines []v1alpha1.BlockQuarantine) error {
	if s := re.Status.Node; s.EndReason != reason {
		return fmt.Errorf("RelayEpoch %s is %q for %q, want Ended for %s", re.Name, s.Phase, s.EndReason, reason)
	}
	for _, q := range quarantines {
		if q.Spec.Node == re.Spec.Node && q.Spec.Block == re.Spec.Block && q.Spec.Reason == reason {
			return nil
		}
	}
	return fmt.Errorf("no BlockQuarantine holds block %s of node %s for %s", re.Spec.Block, re.Spec.Node, reason)
}
