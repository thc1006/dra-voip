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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// JudgeX04 judges the run of variant in dir, which x04lab.sh left as for
// JudgeM12: x04-topology, x04-order on the handover that handover.json
// names, x04-records, x04-route, x04-a-planned-end, x04-a-c-isolation,
// x04-crosstalk, x04-refuse-layers, x04-audio-presence, x04-a-audio,
// x04-c-audio if there is a call c, and, in a variant with the node's
// restart, row 8, x04-a-restart-identity, x04-b-control,
// x04-a-resume-audio and x04-a-hold, and in stale-sender
// x04-stale-quarantine. A file that is missing or does not parse voids
// only the observations that need it, so that what the others show of a
// driver that stopped early still fails.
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
		if err != nil {
			return unnamedOrder(dir, h, err), nil
		}
		if variant == "stale-sender" {
			h.Waits = true
			h.Until, h.Holes = waits(dir, h.New)
		}
		return Order(h), nil
	})
	add("x04-records", func() (g1.Observation, error) { return Records(dir, variant) })
	add("x04-route", func() (g1.Observation, error) { return Route(dir) })
	add("x04-a-planned-end", func() (g1.Observation, error) { return PlannedEnd(dir, variant) })
	add("x04-a-c-isolation", func() (g1.Observation, error) { return Isolation(dir, variant) })
	add("x04-crosstalk", func() (g1.Observation, error) { return Crosstalk(dir, variant) })
	add("x04-refuse-layers", func() (g1.Observation, error) { return RefuseLayers(dir, variant) })
	add("x04-audio-presence", func() (g1.Observation, error) { return AudioPresence(dir, variant) })
	add("x04-a-audio", func() (g1.Observation, error) { return CallAudio(dir, variant, "a") })
	if slices.Contains(steps, "19") {
		add("x04-c-audio", func() (g1.Observation, error) { return CallAudio(dir, variant, "c") })
	}
	if slices.Contains(steps, "8") {
		add("x04-a-restart-identity", func() (g1.Observation, error) { return RestartIdentity(dir, variant) })
		add("x04-b-control", func() (g1.Observation, error) { return BControl(dir, variant) })
		add("x04-a-resume-audio", func() (g1.Observation, error) { return ResumeAudio(dir, variant) })
		add("x04-a-hold", func() (g1.Observation, error) { return Hold(dir, variant) })
	}
	if variant == "stale-sender" {
		add("x04-stale-quarantine", func() (g1.Observation, error) { return StaleQuarantine(dir) })
	}
	return append(obs, missedRow(dir, obs[0])...), nil
}

// waits returns when row 20 ended the wait of claim, relay C's, and why
// that is not known or claim may not be relay C's.
func waits(dir, claim string) (until time.Time, holes []string) {
	steps, at, err := stepTimes(dir)
	if i := slices.Index(steps, "row 20"); i >= 0 {
		until = at[i]
	} else {
		holes = append(holes, "steps.txt has no row 20")
	}
	claims, errC := g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "watch-resourceclaims.json"))
	if err := errors.Join(err, errC); err != nil {
		holes = append(holes, g0a.MaskText(dir, err.Error()))
	}
	if !slices.ContainsFunc(claims, func(c resourceapi.ResourceClaim) bool {
		return string(c.UID) == claim && c.Namespace == "voip-ns2" &&
			slices.ContainsFunc(c.OwnerReferences, func(o metav1.OwnerReference) bool { return o.Kind == "Pod" && o.Name == "relay-c" })
	}) {
		holes = append(holes, fmt.Sprintf("the watch of the claims does not show %s as relay-c's", claim))
	}
	return until, holes
}

// unnamedOrder is x04-order of a handover that lacks a name, as err says:
// a grant of the block from a state other than Available still fails it.
func unnamedOrder(dir string, h Handover, err error) g1.Observation {
	return g1.NewObservation("x04-order", badGrants(h.Record, h.Block), []string{g0a.MaskText(dir, err.Error())})
}

// errNoA voids what needs relay A's names.
var errNoA = errors.New("handover.json names no claim or epoch of A")

// readHandover reads the handover that dir's handover.json names, with
// worker-a's event record, and the new relay's call, or "" if it has none.
// Beside an error for a missing name of the block or the new relay it
// returns the rest; one of the old relay is in the handover's Unread.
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
	h.Record, err = workerRecord(dir)
	if h.Old == "" || h.OldEpoch == "" {
		err = errors.Join(err, errNoA)
	}
	if err != nil {
		h.Unread = g0a.MaskText(dir, err.Error())
	}
	if h.Block == "" || h.New == "" {
		return h.Handover, h.Call, fmt.Errorf("handover.json names no block or claim: %s", b)
	}
	return h.Handover, h.Call, nil
}
