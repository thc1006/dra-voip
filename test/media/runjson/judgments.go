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
	"maps"
	"slices"
	"strings"
	"time"
)

// judgmentKinds are the kinds of judgment; rtcp is M02's,
// judged within M01, path the G2 path's checks of its call,
// ng-forward what the gate sent on to RTPengine, and fork X01's branch
// that only rang.
var judgmentKinds = []string{
	"pass", "negative-arrival", "negative-delivery", "negative-audio", "injection-preconditions",
	"recording-length", "log-anchor", "wav-anchors", "timing", "sdp", "packets", "no-transcoding",
	"own-frequency", "crosstalk", "sender-evidence", "capture-completeness", "clock", "rtcp", "path",
	"ng-forward", "fork",
}

// voidOnly are the kinds that may void or find an injection invalid,
// but not fail. timing notes a late tail in the analysis file instead.
var voidOnly = []JudgmentKind{
	"recording-length", "log-anchor", "wav-anchors", "capture-completeness", "clock",
	"injection-preconditions", "sender-evidence", "timing",
}

// Sensitive reports whether maintenance could have caused j: a
// shortfall could, a packet or path seen could not. A frequency found is
// content, unless it lies within an event's bounds.
func Sensitive(j Judgment) bool {
	switch j.Kind {
	case "sdp", "packets", "no-transcoding", "path", "ng-forward", "fork":
		return false
	case "own-frequency", "crosstalk":
		return j.InEventUncertainty
	case "rtcp":
		// A missing RTCP stream is a shortfall; a bad packet is content.
		return j.Result != "fail" || slices.ContainsFunc(j.Reasons, func(r Reason) bool {
			return reasonKey(r) == "content/rtcp-missing"
		})
	}
	return true
}

// judgments checks the references, results and reasons of each judgment.
func (c *checker) judgments(r *Run) {
	if len(r.NotStarted) > 0 && len(r.Judgments) > 0 {
		c.add("judgments", "must be empty for a run that did not start (notStarted)")
	}
	evidence := map[ID]bool{}
	for _, f := range r.Files {
		evidence[f.ID] = true
	}
	for _, cp := range r.Captures {
		evidence[cp.ID] = true
	}
	for _, in := range r.Injections {
		evidence[in.ID] = true
	}
	dirs := setOf(r.Directions, func(d Direction) DirectionKey { return DirectionKey{d.CallID, d.From, d.To} })
	ids := map[ID]bool{}
	for i, j := range r.Judgments {
		p := index("judgments", i)
		if dup(ids, j.ID) {
			c.add(join(p, "id"), "%s is listed twice", j.ID)
		}
		if j.Direction != nil && !dirs[*j.Direction] {
			c.add(join(p, "direction"), "%q from %s to %s is not in directions", j.Direction.CallID, j.Direction.From, j.Direction.To)
		}
		for k, id := range j.Evidence {
			if !evidence[id] {
				c.add(index(join(p, "evidence"), k), "%s is not a file, capture or injection", id)
			}
		}
		unique(c, join(p, "evidence"), j.Evidence)
		unique(c, join(p, "reasons"), j.Reasons)
		switch {
		case j.EvidenceFrom == nil && j.Result == "fail":
			c.add(join(p, "evidenceFrom"), "is required for a failure")
		case j.EvidenceTo == nil && j.Result == "fail":
			c.add(join(p, "evidenceTo"), "is required for a failure")
		case j.EvidenceFrom != nil && j.EvidenceTo != nil && j.EvidenceTo.Before(*j.EvidenceFrom):
			c.add(join(p, "evidenceTo"), "is before evidenceFrom")
		}
		switch j.Result {
		case "fail":
			if slices.Contains(voidOnly, j.Kind) {
				c.add(join(p, "result"), "is fail, but %s cannot fail", j.Kind)
			}
			if len(j.Reasons) == 0 {
				c.add(join(p, "reasons"), "a failure needs at least one reason")
			}
		case "void", "injection-invalid":
			if len(j.Reasons) == 0 {
				c.add(join(p, "reasons"), "%s needs at least one reason", j.Result)
			}
			// Content is a reason to fail, not to void.
			for k, n := range j.Reasons {
				if strings.HasPrefix(string(n), "content/") {
					c.add(index(join(p, "reasons"), k), "is %s, and a reason to void is not content", n)
				}
			}
		}
		if j.InEventUncertainty && j.Kind != "own-frequency" && j.Kind != "crosstalk" {
			c.add(join(p, "inEventUncertainty"), "is only for own-frequency and crosstalk")
		}
		if want := Sensitive(j); j.MaintenanceSensitive != want {
			c.add(join(p, "maintenanceSensitive"), "is %v, recomputed %v", j.MaintenanceSensitive, want)
		}
	}
}

// misfiled maps the item of a reason to the category it belongs to, for
// the items that belong to one category only.
var misfiled = map[string]string{
	"declared-limit/coverage":     "observation-requirement/coverage",
	"observation-requirement/gap": "declared-limit/gap",
}

// judgmentRules checks what judgments imply for the rest of the run: the
// analysis file, the reasons of the outcome, the checks an item declares,
// unobserved injections and the clocks.
func (c *checker) judgmentRules(r *Run) {
	if len(r.Judgments) > 0 && !slices.ContainsFunc(r.Files, func(f File) bool { return f.Kind == "analysis" }) {
		c.add("files", "need one of kind analysis, which holds the details of the judgments")
	}
	failed := map[JudgmentKind]bool{}
	for i, j := range r.Judgments {
		for k, n := range j.Reasons {
			if want, ok := misfiled[reasonKey(n)]; ok {
				c.add(index(join(index("judgments", i), "reasons"), k), "is %s, want %s", reasonKey(n), want)
			}
		}
		if j.Result == "fail" {
			failed[j.Kind] = true
		}
	}
	if o := r.Outcome; o != nil {
		// The outcome holds every reason the analyzer found.
		have := setOf(o.Reasons, func(n Reason) Reason { return n })
		for _, j := range r.Judgments {
			for _, n := range j.Reasons {
				if j.Result != "holds" && !have[n] {
					c.add("outcome.reasons", "lacks %q of judgment %s", n, j.ID)
				}
			}
		}
		// A declared failure holds only if each of its checks failed.
		if o.Declared == "fail" && o.Holds {
			for _, it := range g0Items {
				variant := slices.Contains(it.variants, string(r.Variant)) || it.variants == nil && r.Variant == ""
				if it.purpose != r.itemPurpose() || it.caseID != r.CaseID || !variant {
					continue
				}
				for _, k := range it.checks {
					if !failed[JudgmentKind(k)] {
						c.add("outcome.holds", "is true, but no %s judgment failed", k)
					}
				}
			}
		}
	}
	// An injection that did not take effect is invalid.
	if slices.ContainsFunc(r.Injections, func(in Injection) bool { return !in.Observed }) &&
		!slices.ContainsFunc(r.Judgments, func(j Judgment) bool { return j.Kind == "injection-preconditions" && j.Result == "injection-invalid" }) {
		c.add("judgments", "need an injection-preconditions judgment that is injection-invalid, since an injection was not observed")
	}
	c.clockVoid(r)
}

// clockVoid checks that each judgment that uses the probes of a VM whose
// clock comparison is void is void too, with the reason of each cause.
func (c *checker) clockVoid(r *Run) {
	if r.Clocks == nil {
		return
	}
	why := r.Clocks.Void()
	for i, j := range r.Judgments {
		p := index("judgments", i)
		have := setOf(j.Reasons, reasonKey)
		for _, id := range j.Evidence {
			for _, key := range why[id] {
				switch {
				case j.Result != "void":
					c.add(join(p, "result"), "is %s, but it uses %s, which needs void with %s", j.Result, id, key)
				case !have[key]:
					c.add(join(p, "reasons"), "lack %s, which %s needs", key, id)
				}
			}
		}
	}
}

// Void returns, by probe file, the reason keys that void the clock
// comparison of its VM. A chronyd journal of the VM or of the lab host
// that steps, spans a reboot or does not cover the probes, and domain
// events that do not cover them, count as causes.
func (k *Clocks) Void() map[ID][]string {
	first, last := span(k.Probes)
	stepped, unseen := map[Name]bool{}, map[Name]bool{}
	for _, ch := range k.Chronyd {
		stepped[ch.Host] = ch.Stepped || ch.BootIDFrom != ch.BootIDTo
		unseen[ch.Host] = ch.CursorFromAt.After(first) || ch.CursorToAt.Before(last)
	}
	ev := k.DomainEvents
	events := ev != nil && ev.Count > 0
	unseenEvents := ev != nil && (ev.From.After(first) || ev.To.Before(last))
	why := map[ID][]string{}
	for _, p := range k.Probes {
		var keys []string
		add := func(cond bool, key string) {
			if cond && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
		add(p.StepHappened || stepped[p.VM] || stepped["lab-host"], "environment-assumption/clock-step")
		add(!p.Feasible, "environment-assumption/clock-infeasible")
		add(p.EmptyIntersections > 0, "environment-assumption/clock-empty")
		add(events, "environment-assumption/domain-event")
		add(p.MaxEpsilonMs != nil && *p.MaxEpsilonMs > k.LimitMs, "declared-limit/epsilon-rel")
		// Probes end at least 100 ms after the last reading, and cover
		// each reading.
		short := p.LastReadingAt != nil && (p.LastT2 == nil || p.LastT2.Before(p.LastReadingAt.Add(100*time.Millisecond)))
		add(short || p.UncoveredReadings > 0 || unseen[p.VM] || unseen["lab-host"] || unseenEvents, "observation-requirement/probe-coverage")
		why[p.File] = keys
	}
	return why
}

// derived checks the verdict, outcome or calibration of a run that
// started against its judgments. A failure that maintenance could cause is
// discounted by a maintenance window it overlaps or by a change of the
// lab's bridge netfilter. A taint bit added during the run discounts no
// failure, but makes a run whose failures are all discounted INVALID.
// For formal runs, the first rule that applies decides:
//  1. a failure that is not discounted: FAIL, whose reasons note a
//     changed bridge netfilter, an added taint and a window of each
//     failure it discounts;
//  2. failures that are all discounted: INVALID, caused by the
//     environment, if one is discounted by the bridge netfilter or a
//     taint was added; otherwise BLOCKED, with the source of a window
//     among the reasons and a rerun required;
//  3. no failure, with a changed bridge netfilter or an added taint:
//     INVALID, caused by the environment, with no rerun;
//  4. otherwise a PASS needs every judgment to hold, and a FAIL with
//     judgments a failed one.
//
// Baseline and robustness runs do not count under rules 2 and 3, under
// rule 1 when the bridge netfilter changed or a taint was added, nor when
// the G0a netns changed during the capture; a failure that is not
// discounted cannot hide in notCounted otherwise. Calibration runs are
// left out for the same reasons; one with such a failure shows a leak and
// is left out for its content.
func (c *checker) derived(r *Run) {
	if v := r.Verdict; v != nil && v.RerunRequired && v.Value != "BLOCKED" {
		c.add("verdict.rerunRequired", "is only for BLOCKED")
	}
	if len(r.NotStarted) > 0 {
		return
	}
	const (
		netfilterKey = "execution/bridge-netfilter-change"
		taintKey     = "execution/kernel-taint-added"
		hostKey      = "execution/host-state-change"
	)
	changed := r.Lab != nil && r.Lab.BridgeNetfilter.Changed
	taint := r.Lab != nil && r.Lab.KernelState.TaintAdded
	host := r.G0aBridgeNetfilter != nil && r.G0aBridgeNetfilter.Ruleset.Changed()
	sources := map[ID]MaintenanceSource{}
	if r.Lab != nil {
		for _, m := range r.Lab.Maintenance {
			sources[m.ID] = m.Source
		}
	}
	// A run blocked by maintenance is run again once.
	replaces := slices.ContainsFunc(r.Reruns, func(rr Rerun) bool { return rr.Category == "maintenance" })
	failed, kept := false, false
	maint := map[string]bool{} // keys of the windows that discount a failure
	var discounted [][]string  // those keys for each failure in a window
	for _, j := range r.Judgments {
		if j.Result != "fail" {
			continue
		}
		failed = true
		inWindow := Sensitive(j) && len(j.MaintenanceWindows) > 0
		kept = kept || !inWindow && (!Sensitive(j) || !changed)
		if !inWindow {
			continue
		}
		var keys []string
		for _, id := range j.MaintenanceWindows {
			key := "maintenance/" + string(sources[id])
			maint[key] = true
			keys = append(keys, key)
		}
		discounted = append(discounted, keys)
	}
	// When no failure is kept, every failure is sensitive, so the bridge
	// netfilter discounts them all if it changed.
	var facts []string
	if changed {
		facts = append(facts, netfilterKey)
	}
	if taint {
		facts = append(facts, taintKey)
	}
	if v := r.Verdict; v != nil {
		reasons := setOf(v.Reasons, reasonKey)
		lacks := func(keys ...string) {
			for _, k := range keys {
				if !reasons[k] {
					c.add("verdict.reasons", "lack %s", k)
				}
			}
		}
		invalid := func(why string, keys ...string) {
			switch {
			case v.Value != "INVALID":
				c.add("verdict.value", "is %s, want INVALID: %s", v.Value, why)
			case v.Cause != "environment":
				c.add("verdict.cause", "is %q, want environment: %s", v.Cause, why)
			default:
				lacks(keys...)
			}
		}
		switch {
		case kept:
			if v.Value != "FAIL" {
				c.add("verdict.value", "is %s, want FAIL: a failure is not discounted", v.Value)
			} else {
				// The facts of the environment go with the FAIL.
				lacks(facts...)
				for _, keys := range discounted {
					if !slices.ContainsFunc(keys, func(k string) bool { return reasons[k] }) {
						c.add("verdict.reasons", "lack the source of a window that discounts a failure, one of %v", keys)
					}
				}
			}
		case failed && len(facts) > 0:
			invalid("every failure is discounted and the environment changed", facts...)
		case failed:
			switch {
			case v.Value != "BLOCKED":
				c.add("verdict.value", "is %s, want BLOCKED: every failure lies in a maintenance window", v.Value)
			case v.RerunRequired && replaces:
				c.add("verdict.rerunRequired", "is true, but this run replaces one blocked by maintenance and is not run again; want false")
			case !v.RerunRequired && !replaces:
				c.add("verdict.rerunRequired", "is false, but a run blocked by maintenance must be run again; want true")
			case !slices.ContainsFunc(v.Reasons, func(n Reason) bool { return maint[reasonKey(n)] }):
				c.add("verdict.reasons", "lack the source of a window, one of %v", slices.Sorted(maps.Keys(maint)))
			}
		case changed || taint:
			invalid("the environment changed during the run", facts...)
		case v.Value == "PASS":
			for i, j := range r.Judgments {
				if j.Result != "holds" {
					c.add("verdict.value", "is PASS, but judgments[%d] is %s", i, j.Result)
				}
			}
		case v.Value == "FAIL" && len(r.Judgments) > 0:
			c.add("verdict.value", "is FAIL, but no judgment failed")
		case v.Value == "BLOCKED":
			c.add("verdict.value", "is BLOCKED, want PASS or another verdict the judgments allow: nothing blocked the run")
		}
	}
	// What keeps a baseline or calibration run from counting.
	var notCount []string
	switch {
	case failed && !kept && len(facts) == 0:
		notCount = slices.Sorted(maps.Keys(maint))
	default:
		notCount = facts
	}
	if host {
		notCount = append(notCount, hostKey)
	}
	if o := r.Outcome; o != nil {
		have := setOf(o.NotCounted, reasonKey)
		switch {
		case len(notCount) > 0 && (o.Holds || !slices.ContainsFunc(notCount, func(k string) bool { return have[k] })):
			c.add("outcome.notCounted", "lacks one of %v, and holds must be false", notCount)
		// The failures of an item that declares fail are what it shows.
		case kept && o.Declared != "fail" && len(notCount) == 0 && len(o.NotCounted) > 0:
			c.add("outcome.notCounted", "must be empty: a failure is not discounted")
		}
	}
	if cal := r.Calibration; cal != nil {
		category, _, _ := strings.Cut(string(cal.ExcludedReason), "/")
		switch {
		case kept && cal.Included:
			c.add("calibration.included", "is true, but a failure shows a leak")
		case kept && (category == "maintenance" || category == "execution"):
			c.add("calibration.excludedReason", "is %s, but a failure shows a leak, which is content", category)
		case !kept && len(notCount) > 0 && (cal.Included || !slices.Contains(notCount, reasonKey(cal.ExcludedReason))):
			c.add("calibration.excludedReason", "is not one of %v, which leave the run out", notCount)
		}
	}
}
