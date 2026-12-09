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

package runjson

import (
	"strings"
	"testing"
)

func TestG0aBridgeNetfilter(t *testing.T) {
	const p = "g0aBridgeNetfilter"
	g := func(r *Run) *G0aBridgeNetfilter { return r.G0aBridgeNetfilter }
	const hostState = "precondition/host-state: the netns has ct rules"
	checkChanges(t, "g0a-baseline", []change{
		{"missing", func(r *Run) { r.G0aBridgeNetfilter = nil }, p, "required in g0a-podman"},
		{"loaded without global", func(r *Run) { g(r).BrNetfilterLoaded = true }, p + ".global", "required"},
		{"all three 1", func(r *Run) {
			g(r).BrNetfilterLoaded, g(r).Global = true, &NFCall{1, 1, 1}
		}, "", ""},
		{"unloaded with global", func(r *Run) { g(r).Global = &NFCall{} }, p + ".global", "not loaded"},
		{"docker with containers", func(r *Run) { r.Environment = "g0a-docker" }, p + ".containers", "only for g0a-podman"},
		{"docker", func(r *Run) { r.Environment, g(r).Containers = "g0a-docker", nil }, "", ""},
		{"ct rules before", func(r *Run) { g(r).Ruleset.Before.CtRules = true; *g(r).Ruleset.After = g(r).Ruleset.Before }, "notStarted", "precondition/host-state"},
		{"nat chain before", func(r *Run) { g(r).Ruleset.Before.NatChain = true; *g(r).Ruleset.After = g(r).Ruleset.Before }, "notStarted", "precondition/host-state"},
		{"started without after", func(r *Run) { g(r).Load.After = nil }, p + ".load.after", "required"},
		{"podman without containers", func(r *Run) { g(r).Containers = nil }, p + ".containers", "required in g0a-podman"},
		{"not started before the bridge", func(r *Run) {
			notStartedBaseline(r, "precondition/kernel-module: nft_numgen is not loaded")
			r.G0aBridgeNetfilter = nil
		}, "", ""},
		{"not started by the host state, without it", func(r *Run) {
			notStartedBaseline(r, hostState)
			r.G0aBridgeNetfilter = nil
		}, p, "required in g0a-podman"},
	})
	checkChanges(t, "g0a-calibration", []change{
		{"calibration with ct rules before", func(r *Run) { g(r).Ruleset.Before.CtRules = true; *g(r).Ruleset.After = g(r).Ruleset.Before }, "notStarted", "precondition/host-state"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"smoke without", func(r *Run) {}, "", ""},
		{"smoke with ct rules", func(r *Run) {
			r.G0aBridgeNetfilter = fixture(t, "g0a-baseline").G0aBridgeNetfilter
			r.G0aBridgeNetfilter.Ruleset.Before.CtRules = true
			*r.G0aBridgeNetfilter.Ruleset.After = r.G0aBridgeNetfilter.Ruleset.Before
		}, "", ""},
		{"not started", func(r *Run) {
			r.G0aBridgeNetfilter = fixture(t, "g0a-baseline").G0aBridgeNetfilter
			notStarted(r, hostState)
			g(r).Ruleset.After, g(r).IPFrag.After, g(r).Load.After = nil, nil, nil
		}, "", ""},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"g0b with", func(r *Run) { r.G0aBridgeNetfilter = fixture(t, "g0a-baseline").G0aBridgeNetfilter }, p, "only for G0a"},
	})
}

// g0aState returns a G0a netfilter state with nothing in the way.
func g0aState() *G0aBridgeNetfilter {
	rs := Ruleset{RulesetSHA256: SHA256(strings.Repeat("4c", 32))}
	return &G0aBridgeNetfilter{
		Netns: "rootless-netns", Bridge: BridgeFlags{Name: "podman1"},
		Ruleset: RulesetPair{rs, &rs}, IPFrag: IPFragPair{IPFrag{}, &IPFrag{}},
		Containers: &Containers{}, Load: LoadPair{Load{}, &Load{}},
	}
}

// notStartedBaseline makes r a baseline run that did not start for reasons.
func notStartedBaseline(r *Run, reasons ...Reason) {
	r.NotStarted, r.Directions, r.Captures, r.CaptureHealth, r.UAs, r.Relays = reasons, nil, nil, nil, nil, nil
	r.Resolved, r.Events, r.NGRequests, r.Injections, r.Judgments = Resolved{}, Events{}, nil, nil, nil
	r.Outcome.Holds, r.Outcome.Reasons, r.Outcome.NotCounted = false, reasons, reasons
}
