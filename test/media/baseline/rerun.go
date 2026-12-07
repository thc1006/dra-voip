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
}

// Item is a G0 baseline item and what it declares.
type Item struct {
	Declared runjson.Declared
	// DeclaredReasons are what a void or injection-invalid item expects
	// among the analyzer's reasons.
	DeclaredReasons []judge.Key
	// Checks are the kinds that must fail when the item declares fail.
	Checks []judge.Kind
	Rerun  Policy
}

// RunResult is what one run of an item came to.
type RunResult struct {
	Judgments []judge.Judgment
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
	// Reasons are those of the run's judgments that do not hold.
	Reasons []string
	Why     string
}

// Next decides what follows a run of it; done lists the categories of
// the reruns already made for the same attempt. A rerun always has a
// reason. For an item declared void or injection-invalid, Next checks the
// declared reasons only to tell a result that stands from an oracle
// error; the outcome of the run is worked out apart from this.
func Next(it Item, r RunResult, done []runjson.RerunCategory) Action {
	a := Action{}
	var fails, voids bool
	for _, j := range r.Judgments {
		if j.Result != judge.Holds {
			a.Reasons = append(a.Reasons, j.Reasons...)
		}
		fails = fails || j.Result == judge.Fail
		voids = voids || j.Result == judge.Void || j.Result == judge.InjectionInvalid
	}
	switch it.Declared {
	case "fail":
		// A FAIL of each declared check is the result; FAILs of other kinds
		// do no harm then.
		voided := false
		for _, k := range it.Checks {
			switch res, seen := result(r.Judgments, k); {
			case !seen && !voids:
				// Nothing was void, so the analyzer left the check out.
				return a.with(OracleError, fmt.Sprintf("declared check %s has no judgment", k))
			case res == judge.Holds:
				return a.with(OracleError, fmt.Sprintf("declared check %s holds", k))
			case res != judge.Fail:
				voided = true
			}
		}
		if !voided {
			return a.with(Keep, "declared checks fail")
		}
		return a.once(done, "void-or-invalid", "a declared check is void")
	case "void", "injection-invalid":
		if fails {
			return a.with(Keep, "a definite violation is not run again")
		}
		for _, k := range it.DeclaredReasons {
			if !slices.ContainsFunc(a.Reasons, func(s string) bool { return judge.KeyOf(s) == k }) {
				return a.with(OracleError, fmt.Sprintf("declared reason %s is missing", k))
			}
		}
		return a.with(Keep, "declared reasons found")
	}
	switch {
	case fails:
		return a.with(Keep, "a definite violation is not run again")
	case voids:
		return a.once(done, "void-or-invalid", "void without a definite violation")
	}
	return a.with(Keep, "every judgment holds")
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
