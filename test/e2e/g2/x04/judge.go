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
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// JudgeX04 judges the run of variant in dir, which x04lab.sh left as for
// JudgeM12: x04-precondition, which decides alone when it does not hold,
// x04-order on the handover that handover.json names, x04-records,
// x04-route, x04-a-planned-end, x04-a-c-isolation, x04-crosstalk and, in
// a variant with the node's restart, row 8, x04-a-restart-identity,
// x04-b-control and x04-a-resume-audio.
func JudgeX04(dir, variant string) ([]g1.Observation, error) {
	h, _, err := readHandover(dir)
	if err != nil {
		return nil, err
	}
	h.Waits = variant == "stale-sender"
	pre, err := Precondition(dir)
	if err != nil {
		return nil, err
	}
	rec, err := Records(dir, variant)
	if err != nil {
		return nil, err
	}
	route, err := Route(dir)
	if err != nil {
		return nil, err
	}
	planned, err := PlannedEnd(dir, variant)
	if err != nil {
		return nil, err
	}
	iso, err := Isolation(dir, variant)
	if err != nil {
		return nil, err
	}
	cross, err := Crosstalk(dir, variant)
	if err != nil {
		return nil, err
	}
	obs := []g1.Observation{pre, Order(h), rec, route, planned, iso, cross}
	if steps, _ := Steps(variant); !slices.Contains(steps, "8") { // Records returned Steps' error
		return obs, nil
	}
	a, err := RestartIdentity(dir)
	if err != nil {
		return nil, err
	}
	b, err := BControl(dir)
	if err != nil {
		return nil, err
	}
	resume, err := ResumeAudio(dir, variant)
	if err != nil {
		return nil, err
	}
	return append(obs, a, b, resume), nil
}

// readHandover reads the handover that dir's handover.json names, with
// worker-a's event record, and the new relay's call, or "" in a variant
// that places none.
func readHandover(dir string) (Handover, string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "handover.json"))
	if err != nil {
		return Handover{}, "", err
	}
	var h struct {
		Handover
		Call string `json:"call"`
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return Handover{}, "", fmt.Errorf("handover.json: %w", err)
	}
	if h.Block == "" || h.New == "" {
		return Handover{}, "", fmt.Errorf("handover.json names no block or claim: %s", b)
	}
	h.Record, err = workerRecord(dir)
	return h.Handover, h.Call, err
}
