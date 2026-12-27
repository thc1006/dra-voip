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

package judge

import (
	"fmt"
	"time"
)

// InjectionFacts is what a run recorded of one injection: a port block,
// with its Counter, or a relay stop, with its Finished and DiedEvent.
type InjectionFacts struct {
	ID   string
	Stop bool
	// Observed is whether the program reported the effect; At is then
	// [E_min, E_max] on the main time line.
	Observed bool
	At       Interval
	// LastBefore is the relay side's last packet to the affected UA before
	// E_max, or before the BYE for a stop not observed; zero if none.
	LastBefore time.Time
	Counter    *Counter
	Finished   *Finished
	// DiedEvent is whether the runtime reported the relay's died event.
	DiedEvent bool
}

// Counter is the injected rule's hit count before and after.
type Counter struct{ Before, After int64 }

// Finished is the stopped relay container's State.FinishedAt, with its
// exit code, error and start.
type Finished struct {
	At, StartedAt time.Time
	ExitCode      int
	Error         string
}

// InjectionRules are the batch's pre-cut tolerance and a port block's
// width limit, and whether a relay stop needs a FinishedAt, as in G0a,
// whose relay is a container.
type InjectionRules struct {
	PreCutTol, WidthMax time.Duration
	FinishedAt          bool
}

// InjectionEvent judges the preconditions of injection f on direction d
// that the event itself sets: it was observed; the relay's last packet
// to the affected UA came within PreCutTol of E_max; a port block's rule
// counted hits and was loaded within WidthMax; a relay stop's FinishedAt,
// if the rules need one, is valid and within call. Each miss makes the
// injection invalid; see unobserved for one that was not observed. Short
// of a miss, a FinishedAt voids it if call has no known start.
func InjectionEvent(d Direction, f InjectionFacts, r InjectionRules, call Interval) Judgment {
	j := Judgment{Direction: d, Kind: InjectionPreconditions, Result: Holds, Evidence: []string{f.ID},
		EvidenceFrom: f.At.From, EvidenceTo: f.At.To}
	if !f.Observed {
		j.Result, j.Reasons = InjectionInvalid, unobserved(f, r, call)
		return j
	}
	var why []string
	if f.LastBefore.IsZero() || f.At.To.Sub(f.LastBefore) > r.PreCutTol {
		why = append(why, TolerancePreCut.Reason(fmt.Sprintf("last packet before E_max at %s, tolerance %v", f.LastBefore.Format(time.RFC3339Nano), r.PreCutTol)))
	}
	fin := f.Finished
	switch {
	case !f.Stop:
		if c := f.Counter; c == nil || c.After <= c.Before {
			why = append(why, ObservationNFTCounter.Reason("the rule's hit count did not rise"))
		}
		if w := f.At.To.Sub(f.At.From); w > r.WidthMax {
			why = append(why, LimitInjectionWidth.Reason(fmt.Sprintf("%v wide, at most %v", w, r.WidthMax)))
		}
	case !r.FinishedAt:
	case fin == nil:
		why = append(why, ObservationFinishedAt.Reason("no FinishedAt"))
	case !exited(*fin, call):
		why = append(why, ObservationFinishedAt.Reason(fmt.Sprintf("FinishedAt %s, exit code %d, error %q, started %s",
			fin.At.Format(time.RFC3339Nano), fin.ExitCode, fin.Error, fin.StartedAt.Format(time.RFC3339Nano))))
	case call.From.IsZero():
		j.Result, j.Reasons = Void, []string{ObservationInput.Reason("FinishedAt may be before the call, whose start is not known")}
	}
	if why != nil {
		j.Result, j.Reasons = InjectionInvalid, why
	}
	return j
}

// unobserved says why injection f, which its observer did not see take
// effect, is invalid. A relay stop did not take effect only if nothing
// else shows its exit either: no died event, no FinishedAt valid within
// call, and the relay's last packet to the UA within PreCutTol of the
// BYE. Otherwise the reasons are what showed it.
func unobserved(f InjectionFacts, r InjectionRules, call Interval) []string {
	if !f.Stop {
		return []string{ObservationInjectionEvent.Reason("the injection was not observed")}
	}
	var why []string
	if f.DiedEvent || f.Finished != nil && exited(*f.Finished, call) {
		why = append(why, ObservationFinishedAt.Reason("the runtime saw the relay exit, which its observer did not"))
	}
	if f.LastBefore.IsZero() || call.To.Sub(f.LastBefore) > r.PreCutTol {
		why = append(why, TolerancePreCut.Reason(fmt.Sprintf("last packet before the BYE at %s, tolerance %v", f.LastBefore.Format(time.RFC3339Nano), r.PreCutTol)))
	}
	if why == nil {
		why = []string{ObservationInjectionEvent.Reason("the relay did not exit: it ran and forwarded until the BYE")}
	}
	return why
}

// exited reports whether fin is valid and within call.
func exited(fin Finished, call Interval) bool {
	return fin.ExitCode != -1 && fin.Error == "" && fin.StartedAt.Before(fin.At) && !fin.At.Before(call.From) && !fin.At.After(call.To)
}

// InjectionOutcome is the result of an injection's negative control from
// its preconditions pre and its negative judgments neg. Once the event
// was observed, a definite violation fails it even if the injection was
// otherwise invalid, whose reasons stay in pre. Short of that, an invalid
// injection makes it injection-invalid, and a void judgment voids it.
func InjectionOutcome(pre, neg []Judgment) Result {
	observed, invalid := true, false
	for _, j := range pre {
		invalid = invalid || j.Result == InjectionInvalid
		for _, r := range j.Reasons {
			observed = observed && KeyOf(r) != ObservationInjectionEvent
		}
	}
	fail, void := false, false
	for _, j := range neg {
		fail = fail || j.Result == Fail
		void = void || j.Result == Void
	}
	switch {
	case observed && fail:
		return Fail
	case invalid:
		return InjectionInvalid
	case void:
		return Void
	}
	return Holds
}
