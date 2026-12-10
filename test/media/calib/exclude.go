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

package calib

import (
	"fmt"
	"strings"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// Gate is the start gate a calibration run was captured under: its
// batch's load1 gate, and Expired if the wait for it ran out.
type Gate struct {
	Load1   float64
	Expired bool
}

// OverLoadGate returns why a calibration run captured under gate g, with
// load l read before the capture, is left out, or "": the wait for the
// gate ran out, or l's load1 is over it. The reason gives the CPU
// pressure too. The suite runs such a run again, once.
func OverLoadGate(g Gate, l Load) string {
	switch {
	case g.Expired:
		return judge.PreconditionHostLoad.Reason(fmt.Sprintf("the wait for the batch's start gate of load1 %g ran out; load1 %g before the capture, with CPU pressure some avg10 %g",
			g.Load1, l.LoadAvg1, l.CPUSomeAvg10))
	case l.LoadAvg1 > g.Load1:
		return judge.PreconditionHostLoad.Reason(fmt.Sprintf("load1 %g before the capture, over the batch's start gate of %g, with CPU pressure some avg10 %g",
			l.LoadAvg1, g.Load1, l.CPUSomeAvg10))
	}
	return ""
}

// HostState is what a calibration run's host must share with the first
// run of its batch: the bridge netfilter reading, and whether the capture
// netns has ct rules or a NAT chain. Ruleset hashes are not compared.
type HostState struct {
	Bridge bridgenf.State
	Netns  oracle.HostState
}

// changed returns the fields of h that differ from o.
func (h HostState) changed(o HostState) []string {
	a, b := h.Bridge, o.Bridge
	a.Bridges, b.Bridges = nil, nil
	out := bridgenf.Changed(a, b)
	if !sameFlags(h.Bridge.Bridges, o.Bridge.Bridges) {
		out = append(out, "Bridges")
	}
	if h.Netns != o.Netns {
		out = append(out, "Netns")
	}
	return out
}

// sameFlags compares the bridges' flags but not their names, which a new
// podman network for each run can change.
func sameFlags(a, b map[string]bridgenf.Flags) bool {
	count := map[bridgenf.Flags]int{}
	for _, f := range a {
		count[f]++
	}
	for _, f := range b {
		count[f]--
	}
	for _, n := range count {
		if n != 0 {
			return false
		}
	}
	return true
}

// Exclusion returns why a calibration run is left out of its batch, nil
// if it is included. It rests on facts, not on thresholds still to be
// calibrated: a failed judgment, such as a leak, which also stops the
// calibration for a look; no injection event; a capture point not whole;
// a WAV that is not pjmedia's; a clean call whose packets mismatched;
// and a host state other than the batch's first run, or changed between
// before and after the capture. Rootless podman also needs a capture
// netns without ct rules or a NAT chain.
func Exclusion(js []judge.Judgment, mismatched []int, before, after, first HostState, podman bool) []string {
	var out []string
	for _, j := range js {
		for _, r := range j.Reasons {
			k := judge.KeyOf(r)
			if j.Result == judge.Fail || j.Kind == judge.CaptureCompleteness ||
				k == judge.ObservationInjectionEvent || k == judge.DerivationWAVStructure {
				out = append(out, r)
			}
		}
	}
	if len(mismatched) > 0 {
		out = append(out, judge.DerivationCleanMatch.Reason(fmt.Sprintf("packets %v of a clean call mismatch", mismatched)))
	}
	if c := before.changed(first); len(c) > 0 {
		out = append(out, judge.PreconditionHostState.Reason("differs from the batch's first run in "+strings.Join(c, ", ")))
	}
	if c := after.changed(before); len(c) > 0 {
		out = append(out, judge.ExecutionHostStateChange.Reason("changed during the capture in "+strings.Join(c, ", ")))
	}
	if podman && (before.Netns.CTRules || before.Netns.NATChain) {
		out = append(out, judge.PreconditionHostState.Reason("the rootless netns has ct rules or a NAT chain"))
	}
	return out
}
