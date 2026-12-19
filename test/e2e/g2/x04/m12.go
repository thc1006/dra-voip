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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// JudgeM12 judges the run of M12 in dir, which holds node-worker-a.log,
// the log of dra-voip-node on worker-a, and handover.json, the block of
// the handover and the Claim UID of the relay that took it. A handover that
// did not happen as X04's order asks leaves M12 nothing to judge: its
// precondition is void.
func JudgeM12(dir string) ([]g1.Observation, error) {
	b, err := os.ReadFile(filepath.Join(dir, "handover.json"))
	if err != nil {
		return nil, err
	}
	var h Handover
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, fmt.Errorf("handover.json: %w", err)
	}
	if h.Block == "" || h.New == "" {
		return nil, fmt.Errorf("handover.json names no block or no claim: %s", b)
	}
	f, err := os.Open(filepath.Join(dir, "node-worker-a.log"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	if h.Record, err = g1.ReadEvents(f); err != nil {
		return nil, fmt.Errorf("node-worker-a.log: %w", err)
	}
	var voids []string
	if o := Order(h); o.Result != "holds" {
		voids = append(voids, fmt.Sprintf("x04-order: %s %v", o.Result, o.Reasons))
	}
	return []g1.Observation{g1.NewObservation("m12-precondition", nil, voids)}, nil
}
