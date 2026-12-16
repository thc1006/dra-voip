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
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// coolingTime is how long dra-voip-node keeps a block Cooling with no
// packet to its media ports.
const coolingTime = 30 * time.Second

// Reused returns an error unless a's block, in record, the events of its
// node, went from Cooling to Available after a's epoch-ready before any
// other epoch was ready on it or next's claim was prepared, at least
// coolingTime after last, the latest time a packet reached the block,
// and next, the RelayEpoch of the block after a, has a new Claim UID and
// epoch, ready only after that.
func Reused(record []events.Event, a, next v1alpha1.RelayEpoch, last time.Time) error {
	block := a.Spec.Block
	type data struct{ Claim, Epoch, Block, From, To, CDIID string }
	ds := make([]data, len(record))
	start := -1
	for i, e := range record {
		_ = json.Unmarshal(e.Data, &ds[i]) // other kinds leave fields empty
		if e.Kind == "epoch-ready" && start < 0 && ds[i].Epoch == a.Spec.Epoch {
			start = i
		}
	}
	if start < 0 {
		return fmt.Errorf("no epoch-ready of epoch %s in the record", a.Spec.Epoch)
	}
	var errs []error
	free := -1
	for i := start + 1; i < len(record) && free < 0; i++ {
		d := ds[i]
		switch k := record[i].Kind; {
		case k == "block-state" && d.Block == block && d.From == "Cooling" && d.To == "Available":
			free = i
			if at := time.Unix(0, record[i].Realtime); at.Sub(last) < coolingTime {
				errs = append(errs, fmt.Errorf("block %s was Available at %s, %v after its last packet, want %v or more",
					block, at.UTC().Format(time.TimeOnly), at.Sub(last).Round(time.Millisecond), coolingTime))
			}
		case k == "epoch-ready" && d.Block == block:
			errs = append(errs, fmt.Errorf("epoch %s was ready on block %s before the block was Available", d.Epoch, block))
		case k == "prepare-result" && d.Claim == next.Spec.ClaimUID && d.CDIID != "":
			errs = append(errs, fmt.Errorf("claim %s was prepared before block %s was Available", d.Claim, block))
		}
	}
	if free < 0 {
		return errors.Join(append(errs, fmt.Errorf("block %s never went from Cooling to Available after epoch %s", block, a.Spec.Epoch))...)
	}
	if next.Spec.Block != block || next.Spec.ClaimUID == a.Spec.ClaimUID || next.Spec.Epoch == a.Spec.Epoch {
		errs = append(errs, fmt.Errorf("RelayEpoch %s has block %s, Claim UID %s and epoch %s; want block %s with a Claim UID other than %s and an epoch other than %s",
			next.Name, next.Spec.Block, next.Spec.ClaimUID, next.Spec.Epoch, block, a.Spec.ClaimUID, a.Spec.Epoch))
	}
	if !slices.ContainsFunc(record[free+1:], func(e events.Event) bool {
		var d data
		return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == next.Spec.Epoch && d.Block == block
	}) {
		errs = append(errs, fmt.Errorf("no epoch-ready of epoch %s on block %s after it was Available", next.Spec.Epoch, block))
	}
	return errors.Join(errs...)
}
