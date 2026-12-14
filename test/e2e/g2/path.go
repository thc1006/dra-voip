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
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// PathCall is the call of the path case: ua-a calls ua-b for 20 s.
var PathCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

// Path judges a run of the path case from dir, which path.sh filled: the
// inventory, the call that Place left in dir/call, and the RelayEpoch,
// journal and node record of the relay that was drained after the call.
// A file it cannot read makes the error one of the setup.
func Path(dir string) error {
	var eos v1alpha1.EndpointOwnershipList
	var re v1alpha1.RelayEpoch
	var bqs v1alpha1.BlockQuarantineList
	err := errors.Join(readJSON(dir, "endpointownerships.json", &eos), readJSON(dir, "relayepoch.json", &re),
		readJSON(dir, "blockquarantines.json", &bqs))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	block, err := blockOf(eos.Items, re)
	record, rerr := nodeRecord(filepath.Join(dir, "summary", "node-"+re.Spec.Node+"-events.jsonl"))
	records, jerr := journal.Records(filepath.Join(dir, "ng.journal"))
	caller, aerr := os.ReadFile(filepath.Join(dir, "call", PathCall.Caller, "out/pjsua.log"))
	callee, berr := os.ReadFile(filepath.Join(dir, "call", PathCall.Callee, "out/pjsua.log"))
	if err := errors.Join(err, rerr, jerr, aerr, berr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	errs := []error{Drawn(eos.Items)}
	if sides, err := ReadSides(bytes.NewReader(caller), bytes.NewReader(callee)); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, InBlock(PathCall.Caller, sides.Caller, block), InBlock(PathCall.Callee, sides.Callee, block),
			Offered(records, re.Spec.Epoch, sides.CallID))
	}
	// Heard takes only the UAs' tones from the topology.
	errs = append(errs, Heard(filepath.Join(dir, "call"), topology.G0a(), PathCall), Drained(re, record, bqs.Items))
	return errors.Join(errs...)
}

// readJSON decodes dir's file name into v.
func readJSON(dir, name string, v any) error {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// blockOf returns the block of re's relay from the inventory.
func blockOf(eos []v1alpha1.EndpointOwnership, re v1alpha1.RelayEpoch) (v1alpha1.BlockEntry, error) {
	for _, eo := range eos {
		for _, b := range eo.Spec.Blocks {
			if b.Name == re.Spec.Block {
				return b, nil
			}
		}
	}
	return v1alpha1.BlockEntry{}, fmt.Errorf("no EndpointOwnership has block %q of RelayEpoch %s", re.Spec.Block, re.Name)
}

// nodeRecord reads the events of a dra-voip-node from file, one a line.
func nodeRecord(file string) ([]events.Event, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []events.Event
	for line := range bytes.Lines(b) {
		var e events.Event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		out = append(out, e)
	}
	return out, nil
}
