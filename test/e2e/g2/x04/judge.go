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
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// JudgeX04 judges the run of variant in dir, which x04lab.sh left as for
// JudgeM12: x04-topology, x04-order on the handover that handover.json
// names, x04-records, x04-route, x04-a-planned-end, x04-a-c-isolation,
// x04-crosstalk and, in a variant with the node's restart, row 8,
// x04-a-restart-identity, x04-b-control and x04-a-resume-audio. A file that
// is missing or does not parse voids only the observations that need it, so
// that what the others show of a driver that stopped early still fails.
func JudgeX04(dir, variant string) ([]g1.Observation, error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, err
	}
	obs := []g1.Observation{Topology(dir)}
	add := func(kind string, judge func() (g1.Observation, error)) {
		o, err := judge()
		if err != nil {
			o = g1.NewObservation(kind, nil, []string{g0a.MaskText(dir, err.Error())})
		}
		obs = append(obs, o)
	}
	add("x04-order", func() (g1.Observation, error) {
		h, _, err := readHandover(dir)
		return Order(h), err
	})
	add("x04-records", func() (g1.Observation, error) { return Records(dir, variant) })
	add("x04-route", func() (g1.Observation, error) { return Route(dir) })
	add("x04-a-planned-end", func() (g1.Observation, error) { return PlannedEnd(dir, variant) })
	add("x04-a-c-isolation", func() (g1.Observation, error) { return Isolation(dir, variant) })
	add("x04-crosstalk", func() (g1.Observation, error) { return Crosstalk(dir, variant) })
	if slices.Contains(steps, "8") {
		add("x04-a-restart-identity", func() (g1.Observation, error) { return RestartIdentity(dir) })
		add("x04-b-control", func() (g1.Observation, error) { return BControl(dir) })
		add("x04-a-resume-audio", func() (g1.Observation, error) { return ResumeAudio(dir, variant) })
	}
	// Only a run whose driver missed a step has x04-missed.
	if o, ok, err := Missed(dir); ok {
		// Another topology may be why.
		if o.Result == "fail" && obs[0].Result != "holds" {
			o = g1.NewObservation(o.Kind, nil, []string{fmt.Sprintf("x04-topology does not hold beside %v", o.Reasons)})
		}
		add("x04-missed", func() (g1.Observation, error) { return o, err })
	}
	return obs, nil
}

// readHandover reads the handover that dir's handover.json names, with
// worker-a's event record, and the new relay's call, or "" if it has none.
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
	if h.Record, err = workerRecord(dir); err != nil {
		h.Unread = g0a.MaskText(dir, err.Error())
	}
	return h.Handover, h.Call, nil
}
