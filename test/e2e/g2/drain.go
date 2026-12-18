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
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Drained returns an error unless the relay of re ended in a planned
// drain: re is Ended for PlannedEnd, record, the events of its node,
// moves its block from Draining to Cleaning, then to Cooling and
// Available after re's epoch-ready, and neither record from there on nor
// quarantines quarantine the block.
func Drained(re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine) error {
	var errs []error
	// dra-voip-node writes an end reason only with Ended.
	if s := re.Status.Node; s.EndReason != "PlannedEnd" {
		errs = append(errs, fmt.Errorf("RelayEpoch %s is %q for %q, want Ended for PlannedEnd", re.Name, s.Phase, s.EndReason))
	}
	block := re.Spec.Block
	// The record may hold an earlier relay's drain of the same block.
	var after []events.Event
	if i := slices.IndexFunc(record, func(e events.Event) bool {
		var d struct{ Epoch string }
		return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == re.Spec.Epoch
	}); i >= 0 {
		after = record[i+1:]
	} else {
		errs = append(errs, fmt.Errorf("no epoch-ready of epoch %s in the record", re.Spec.Epoch))
	}
	var moves []string // after the block went to Draining
	draining := false
	for _, e := range after {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if d.To == "Quarantined" {
			errs = append(errs, fmt.Errorf("block %s went from %s to Quarantined", block, d.From))
		}
		if draining {
			moves = append(moves, d.From+" to "+d.To)
		}
		draining = draining || d.To == "Draining"
	}
	want := []string{"Draining to Cleaning", "Cleaning to Cooling", "Cooling to Available"}
	switch {
	case !draining:
		errs = append(errs, fmt.Errorf("block %s never went to Draining", block))
	case len(moves) < len(want) || !slices.Equal(moves[:len(want)], want):
		errs = append(errs, fmt.Errorf("block %s went %q after Draining, want %q", block, moves, want))
	}
	for _, q := range quarantines {
		if q.Spec.Block == block {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s names block %s for %s", q.Name, block, q.Spec.Reason))
		}
	}
	return errors.Join(errs...)
}

// Quarantined returns an error unless the relay of re ended unplanned, re
// being Ended for UnplannedEnd, and a BlockQuarantine of re's node holds
// its block for that reason.
func Quarantined(re v1alpha1.RelayEpoch, quarantines []v1alpha1.BlockQuarantine) error {
	if s := re.Status.Node; s.EndReason != "UnplannedEnd" {
		return fmt.Errorf("RelayEpoch %s is %q for %q, want Ended for UnplannedEnd", re.Name, s.Phase, s.EndReason)
	}
	for _, q := range quarantines {
		if q.Spec.Node == re.Spec.Node && q.Spec.Block == re.Spec.Block && q.Spec.Reason == "UnplannedEnd" {
			return nil
		}
	}
	return fmt.Errorf("no BlockQuarantine holds block %s of node %s for UnplannedEnd", re.Spec.Block, re.Spec.Node)
}
