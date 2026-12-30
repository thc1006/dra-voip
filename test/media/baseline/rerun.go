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

// Package baseline holds the items of the G0 baseline and decides when a
// run of one is run again. It runs no containers, so G0a and G0b share it.
package baseline

import (
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Policy says when a run of a G0 baseline item is run again.
type Policy struct {
	// EnvOnly is for the items declared void or injection-invalid: they
	// are run again only for causes in the environment. Other items run a
	// void or ineffective-injection run again once.
	EnvOnly bool
	// Pauses is how often a run whose pause missed the span the anchors
	// check is run again: 3 for T8 400ms.
	Pauses int
}

// Item is a G0 baseline item and what it declares.
type Item struct {
	CaseID  string
	Variant string
	// Envs are the environments it runs in; nil is all three.
	Envs     []runjson.Environment
	Declared runjson.Declared
	// DeclaredReasons are what a void or injection-invalid item expects
	// among the analyzer's reasons.
	DeclaredReasons []judge.Key
	// Checks are the kinds that must fail when the item declares fail.
	Checks []judge.Kind
	// Premises are what a void or injection-invalid item must reach
	// before its reasons count.
	Premises []Premise
	Rerun    Policy
	// Query is set when each run queries the relay of every call, so
	// that no transcoding is judged: M01, crosstalk, M20 but for
	// wrong-advertised-ip, and G0a's T2.
	Query bool
}

// RunResult is what one run of an item came to.
type RunResult struct {
	Judgments []judge.Judgment
	// NotCounted are the reasons the run does not count, from outside the
	// oracle: a premise not met, a change of host state, maintenance.
	NotCounted []string
	// PauseMissed is set when T8's pause missed the span the anchors
	// check. Next adds an execution/premise reason if NotCounted has none.
	PauseMissed bool
	// Mix is where self-test 4a's third tone came in; nil if not found.
	Mix *judge.Mix
}

// Decision says what follows a run.
type Decision int

const (
	// Keep: the run's result stands.
	Keep Decision = iota
	// Rerun: the run is run again.
	Rerun
	// Uncounted: the run does not count and is not run again. Its group
	// is run three times once the cause is known.
	Uncounted
	// OracleError: the run gave a definite result other than the one
	// declared, so the oracle is wrong. It is not run again.
	OracleError
)

// Action is what follows a run, and why.
type Action struct {
	Decision Decision
	// Category is set for a rerun.
	Category runjson.RerunCategory
	// Reasons are the run's NotCounted, with an execution/premise reason
	// for a missed pause if it has none, then those of its judgments that
	// do not hold.
	Reasons []string
	Why     string
}

// Next decides what follows a run of it; done lists the categories of
// the reruns already made for the same attempt. A rerun always has a
// reason. It decides the run as Outcome does: a failure that undoes the
// item stands even with a premise not met, a run that lacks a kind it
// must be judged on does not count for timing and is an oracle error
// otherwise, a run that holds is kept, and a missing declared result is
// an oracle error. A void run is run again.
func Next(it Item, r RunResult, done []runjson.RerunCategory) Action {
	a := Action{}
	for _, j := range r.Judgments {
		if j.Result != judge.Holds {
			a.Reasons = append(a.Reasons, j.Reasons...)
		}
	}
	failure, held, seen, why := decide(it, r.Judgments, r.Mix)
	if len(r.NotCounted) > 0 || r.PauseMissed {
		nc := slices.Clone(r.NotCounted)
		if r.PauseMissed && !slices.ContainsFunc(nc, func(s string) bool { return judge.KeyOf(s) == judge.ExecutionPremise }) {
			nc = append(nc, judge.ExecutionPremise.Reason("the pause missed the span the anchors check"))
		}
		a.Reasons = append(nc, a.Reasons...)
		if !failure || slices.ContainsFunc(nc, func(s string) bool { return judge.KeyOf(s) != judge.ExecutionPremise }) {
			return a.environment(it, r, failure, done)
		}
	}
	k, lacks := missing(it, r.Judgments)
	switch {
	case !failure && lacks && k == judge.Timing:
		return a.with(Uncounted, "timing is not judged")
	case !failure && lacks:
		return a.with(OracleError, fmt.Sprintf("no %s judgment", k))
	case failure || held:
		return a.with(Keep, why)
	case !seen:
		return a.with(OracleError, why)
	}
	return a.once(done, "void-or-invalid", why)
}

// result sums up the judgments of kind k: fail if one fails, holds if
// all hold, and void otherwise. seen is false if there are none.
func result(js []judge.Judgment, k judge.Kind) (res judge.Result, seen bool) {
	held := true
	for _, j := range js {
		if j.Kind != k {
			continue
		}
		if j.Result == judge.Fail {
			return judge.Fail, true
		}
		seen, held = true, held && j.Result == judge.Holds
	}
	if seen && held {
		return judge.Holds, true
	}
	return judge.Void, seen
}

// environment decides on a run that does not count for a cause outside
// the oracle. A container that did not come up leaves a capture
// incomplete, which is a premise not met: such a run is run again once.
// A run over the load gate, held back by its netem gate, whose monitors
// did not start, that stopped at a step before its call or with a capture
// that cannot be read is also run again once. A run blocked by
// maintenance or with a change of host state goes on to the rules below.
// Any other reason, such as a missing kernel module or a tainted kernel,
// leaves the run uncounted.
func (a Action) environment(it Item, r RunResult, fails bool, done []runjson.RerunCategory) Action {
	blocked, hostState, load, netem, stopped, unread := false, false, false, false, false, false
	for _, s := range r.NotCounted {
		switch k := judge.KeyOf(s); {
		case k.Category() == "maintenance":
			blocked = true
		case k == judge.ExecutionHostStateChange:
			hostState = true
		case k == judge.PreconditionHostLoad:
			load = true
		case k == judge.PreconditionNetem:
			netem = true
		case k == judge.ExecutionNotStarted || k == judge.ObservationMonitorReady:
			stopped = true
		case k == judge.ObservationInput:
			unread = true
		case k != judge.ExecutionPremise:
			// A tainted kernel, a change of bridge netfilter or another
			// reason the run did not start.
			return a.with(Uncounted, fmt.Sprintf("%s is not run again", k))
		}
	}
	switch {
	case blocked && slices.Contains(done, "maintenance"):
		return a.with(Uncounted, "blocked by maintenance twice")
	case blocked:
		// Outside the limit on reruns.
		return a.rerun("maintenance", "blocked by maintenance")
	case load:
		// Left out, and the variant run again once, whatever its limit.
		return a.once(done, "environment", "over the host's load gate")
	case netem:
		return a.once(done, "environment", "held back by the netem gate")
	case stopped:
		return a.once(done, "environment", "stopped before its call")
	case unread:
		return a.once(done, "environment", "a capture could not be read")
	case !it.Rerun.EnvOnly:
		return a.with(Uncounted, "a run with a limit of one rerun does not count")
	case fails:
		return a.with(Uncounted, "a definite violation is not run again")
	case r.PauseMissed && it.Rerun.Pauses > 0 && !hostState:
		// A change of host state takes the one environment rerun instead.
		if n := count(done, "t8-pause"); n < it.Rerun.Pauses {
			return a.rerun("t8-pause", "the pause missed the anchor check")
		}
		return a.with(Uncounted, fmt.Sprintf("the pause missed the anchor check %d times", it.Rerun.Pauses+1))
	}
	return a.once(done, "environment", "causes in the environment")
}

func count(done []runjson.RerunCategory, c runjson.RerunCategory) int {
	n := 0
	for _, d := range done {
		if d == c {
			n++
		}
	}
	return n
}

func (a Action) with(d Decision, why string) Action {
	a.Decision, a.Why = d, why
	return a
}

// once reruns with category c unless a void-or-invalid or environment
// rerun was made already: together they are run again at most once.
func (a Action) once(done []runjson.RerunCategory, c runjson.RerunCategory, why string) Action {
	for _, d := range done {
		if d == "void-or-invalid" || d == "environment" {
			return a.with(Uncounted, why+", after a rerun")
		}
	}
	return a.rerun(c, why)
}

// rerun reruns with category c. A rerun without a reason cannot be
// recorded, so the run does not count instead.
func (a Action) rerun(c runjson.RerunCategory, why string) Action {
	if len(a.Reasons) == 0 {
		return a.with(Uncounted, why+", with no reason given")
	}
	a.Category = c
	return a.with(Rerun, why)
}
