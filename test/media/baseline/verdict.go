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

package baseline

import (
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Seen is what a run of an item showed.
type Seen struct {
	Judgments []judge.Judgment
	// Premises are the premises the run reached, and Missed why it did
	// not reach one, where that is known.
	Premises []Premise
	Missed   map[Premise]string
	// Mix is where self-test 4a's third tone came in; nil if not found.
	Mix *judge.Mix
}

// Outcome compares what a run of it showed with what it declares, and
// says why it holds or not. Its reasons are those of every judgment that
// does not hold, and derivation/declared-result when the run reached its
// premises but not the declared result. A failure undoes any item but
// one declared fail; short of that, a premise the run did not reach
// comes first, and the run does not count. RTCP missing on a leg counts
// for M01 alone. A kind the analyzer always judges, missing, is an oracle
// error, but a run that lacks the timing judgment it needs does not
// count, as not judged.
func Outcome(it Item, s Seen) (runjson.Outcome, string) {
	o := runjson.Outcome{Declared: it.Declared}
	for _, k := range it.DeclaredReasons {
		o.DeclaredReasons = append(o.DeclaredReasons, runjson.Reason(k.Reason("declared")))
	}
	for _, j := range s.Judgments {
		for _, r := range j.Reasons {
			if j.Result != judge.Holds && !slices.Contains(o.Reasons, runjson.Reason(r)) {
				o.Reasons = append(o.Reasons, runjson.Reason(r))
			}
		}
	}
	failure, held, seen, why := decide(it, s.Judgments, s.Mix)
	if failure {
		return o, why
	}
	for _, p := range it.Premises {
		if !slices.Contains(s.Premises, p) {
			why := string(p) + " not reached"
			if m := s.Missed[p]; m != "" {
				why += ": " + m
			}
			r := runjson.Reason(judge.ExecutionPremise.Reason(why))
			o.NotCounted = []runjson.Reason{r}
			o.Reasons = append([]runjson.Reason{r}, o.Reasons...)
			return o, fmt.Sprintf("premise %s not reached", p)
		}
	}
	k, ok := missing(it, s.Judgments)
	if ok && k == judge.Timing {
		r := runjson.Reason(judge.ExecutionNotJudged.Reason("the run has no timing judgment"))
		o.NotCounted = []runjson.Reason{r}
		o.Reasons = append([]runjson.Reason{r}, o.Reasons...)
		return o, "timing is not judged"
	}
	if ok {
		why := fmt.Sprintf("no %s judgment", k)
		o.Reasons = append(o.Reasons, runjson.Reason(judge.DerivationDeclaredResult.Reason(why)))
		return o, why
	}
	if !seen {
		o.Reasons = append(o.Reasons, runjson.Reason(judge.DerivationDeclaredResult.Reason(why)))
	}
	o.Holds = held
	return o, why
}

// PauseMissed reports whether the first premise of it that s did not
// reach is the pause in the span the anchors check: T8 400ms runs again
// for that alone, up to it.Rerun.Pauses times.
func (s Seen) PauseMissed(it Item) bool {
	if it.Rerun.Pauses == 0 {
		return false
	}
	i := slices.IndexFunc(it.Premises, func(p Premise) bool { return !slices.Contains(s.Premises, p) })
	return i >= 0 && it.Premises[i] == PremisePauseInCheck
}

// Overturned reports whether a judgment of js undoes a run of it, whatever
// else the run showed.
func Overturned(it Item, js []judge.Judgment) bool {
	failure, _, _, _ := decide(it, js, nil)
	return failure
}

// decide says how a run of it came out apart from its premises: failure
// when a judgment undoes it, otherwise whether it holds, with seen false
// when the declared result is missing. Outcome and Next both use it.
func decide(it Item, js []judge.Judgment, mix *judge.Mix) (failure, held, seen bool, why string) {
	if it.CaseID != "M01" {
		js = slices.DeleteFunc(slices.Clone(js), RTCPMissing)
	}
	if why, ok := failed(it, js); ok {
		return true, false, true, why
	}
	held, seen, why = holds(it, js)
	if held && it.CaseID == "selftest" && it.Variant == "4a" {
		held, why = mixed(mix)
		seen = held
	}
	return false, held, seen, why
}

// everyRun are the kinds the analyzer judges in every run; passKinds are
// those it adds in a run declared pass. A negative item also needs both
// negative kinds and the sender's evidence. A condition is timing: T1's
// first sample and T2's jitter buffer delay, and T2's negative control.
var (
	everyRun  = []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors}
	passKinds = []judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk}
)

// missing returns a kind that a run of it declared pass, negative or
// condition must be judged on and js lack: without it, every judgment
// holding would say nothing of that check.
func missing(it Item, js []judge.Judgment) (judge.Kind, bool) {
	var need []judge.Kind
	switch it.Declared {
	case "pass":
		need = append(slices.Clone(everyRun), passKinds...)
	case "negative":
		need = slices.Concat(everyRun, negatives, []judge.Kind{judge.SenderEvidence})
	case "condition":
		need = append(slices.Clone(everyRun), judge.Timing)
		if it.CaseID == "T2" {
			need = append(need, negatives...)
		}
	}
	if it.Query {
		need = append(need, judge.NoTranscoding)
	}
	// N02's cut direction leaves the other one to pass, and must reach the
	// NAT that cuts it.
	if it.CaseID == "N02" && it.Declared == "negative" {
		need = slices.Concat(need, passKinds, []judge.Kind{judge.Path})
	}
	// X01 also judges the branch that only rang.
	if it.CaseID == "X01" {
		need = append(need, judge.Fork)
	}
	for _, k := range need {
		if !slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Kind == k }) {
			return k, true
		}
	}
	return "", false
}

// RTCPMissing reports whether j fails only for a leg without RTCP.
func RTCPMissing(j judge.Judgment) bool {
	return j.Kind == judge.RTCP && len(j.Reasons) > 0 &&
		!slices.ContainsFunc(j.Reasons, func(r string) bool { return judge.KeyOf(r) != judge.ContentRTCPMissing })
}

// mixed says whether self-test 4a's crosstalk is the declared one: the
// third tone came in where the peer's file mixes it in, beside the
// peer's tone.
func mixed(m *judge.Mix) (bool, string) {
	switch {
	case m == nil:
		return false, "the frame where the third tone starts is not in the recording"
	case !m.Holds():
		return false, fmt.Sprintf("the third tone is not mixed in where it starts: %+v", *m)
	}
	return true, "declared checks fail, with the third tone mixed in"
}

// failed says why a run of it does not hold whatever else it showed: a
// judgment fails, or a clean call of a pass item did not match frame for
// frame. An item declared fail is left to holds.
func failed(it Item, js []judge.Judgment) (string, bool) {
	if it.Declared == "fail" {
		return "", false
	}
	if it.Declared == "pass" && slices.ContainsFunc(js, func(j judge.Judgment) bool { return hasKey(j, judge.DerivationCleanMatch) }) {
		return "a clean call did not match frame for frame", true
	}
	for _, j := range js {
		if j.Result == judge.Fail {
			return fmt.Sprintf("%s fails", j.Kind), true
		}
	}
	return "", false
}

// holds decides an outcome from judgments with no failure that undoes
// it; seen is false when the declared result is missing. An item
// declared fail holds if each declared check fails, whatever else fails;
// a declared check that holds, or has no judgment with nothing void, is
// a missing result even beside a void one.
// A void or injection-invalid item holds if each declared reason is on a
// judgment with the declared result, whatever else is void. Pass and
// negative need a judgment of their kind; they and condition need every
// judgment to hold.
func holds(it Item, js []judge.Judgment) (held, seen bool, why string) {
	switch it.Declared {
	case "fail":
		voids := slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Result == judge.Void || j.Result == judge.InjectionInvalid })
		for _, k := range it.Checks {
			switch res, found := result(js, k); {
			case !found && !voids:
				return false, false, fmt.Sprintf("declared check %s has no judgment", k)
			case res == judge.Holds:
				return false, false, fmt.Sprintf("declared check %s holds", k)
			case why == "" && !found:
				// With something void, the analyzer may have had no input for it.
				why = fmt.Sprintf("declared check %s has no judgment", k)
			case why == "" && res != judge.Fail:
				why = fmt.Sprintf("declared check %s is %s", k, res)
			}
		}
		if why != "" {
			return false, true, why
		}
		return true, true, "declared checks fail"
	case "void", "injection-invalid":
		for _, k := range it.DeclaredReasons {
			if !slices.ContainsFunc(js, func(j judge.Judgment) bool { return string(j.Result) == string(it.Declared) && hasKey(j, k) }) {
				return false, false, fmt.Sprintf("declared reason %s is missing", k)
			}
		}
		return true, true, "declared reasons found"
	case "pass":
		if !slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Kind == judge.Pass }) {
			return false, false, "no pass judgment"
		}
	case "negative":
		if !slices.ContainsFunc(js, func(j judge.Judgment) bool { return slices.Contains(negatives, j.Kind) }) {
			return false, false, "no negative judgment"
		}
	}
	if len(js) == 0 {
		return false, false, "no judgment"
	}
	for _, j := range js {
		if j.Result != judge.Holds {
			return false, true, fmt.Sprintf("%s is %s", j.Kind, j.Result)
		}
	}
	return true, true, "every judgment holds"
}

func hasKey(j judge.Judgment, k judge.Key) bool {
	return slices.ContainsFunc(j.Reasons, func(r string) bool { return judge.KeyOf(r) == k })
}
