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

// g0aBridgeNetfilter checks the netfilter state of the G0a netns.
// It has no ok and does not stop a smoke run. Podman calibration
// and baseline runs need a netns without ct rules or a nat chain before
// the capture; if it had either, the state changed after the check and
// before the start, and notStarted says so. G0a smoke runs may still
// leave the field out, as may one whose run or g0a-bridge-netfilter check
// failed.
func (c *checker) g0aBridgeNetfilter(r *Run) {
	g := r.G0aBridgeNetfilter
	// A run stopped before its bridge existed could read none of it, unless
	// the reading is what stopped it.
	early := len(r.NotStarted) > 0 && !setOf(r.NotStarted, reasonKey)["precondition/host-state"]
	switch {
	case g == nil && r.g0a() && r.Purpose != "smoke" && !early && !r.failed("run") && !r.failed("g0a-bridge-netfilter"):
		c.add("g0aBridgeNetfilter", "is required in %s", r.Environment)
	case g != nil && !r.g0a():
		c.add("g0aBridgeNetfilter", "is only for G0a runs")
	}
	if g == nil {
		return
	}
	const p = "g0aBridgeNetfilter"
	switch {
	case g.BrNetfilterLoaded && g.Global == nil:
		c.add(p+".global", "is required when br_netfilter is loaded")
	case !g.BrNetfilterLoaded && g.Global != nil:
		c.add(p+".global", "is set, but br_netfilter is not loaded")
	}
	switch podman := r.Environment == "g0a-podman"; {
	case g.Containers != nil && !podman:
		c.add(p+".containers", "is only for g0a-podman")
	case g.Containers == nil && podman:
		c.add(p+".containers", "is required in g0a-podman")
	}
	if len(r.NotStarted) == 0 && !r.failed("run") {
		for _, f := range []struct {
			name string
			set  bool
		}{{"ruleset.after", g.Ruleset.After != nil}, {"ipFrag.after", g.IPFrag.After != nil}, {"load.after", g.Load.After != nil}} {
			if !f.set {
				c.add(join(p, f.name), "is required for a run that started")
			}
		}
	}
	gated := r.Environment == "g0a-podman" && (r.Purpose == "calibration" || r.Purpose == "baseline")
	if before := g.Ruleset.Before; gated && (before.CtRules || before.NatChain) && !setOf(r.NotStarted, reasonKey)["precondition/host-state"] {
		c.add("notStarted", "lacks precondition/host-state, but the netns had ct rules or a nat chain before the capture")
	}
}
