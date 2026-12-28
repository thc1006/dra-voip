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

package g3

import (
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeCheck is g1's judge of a check; tests replace it, since it analyzes
// a run's captures.
var judgeCheck = g1.JudgeCheck

// callThroughC judges d13-call: relay-2 on worker-c became a candidate, and
// the call in dir passes M01's oracle. stopped is the step of the transfer
// that did not succeed, if any.
func callThroughC(dir, stopped string) g1.Observation {
	kind := "d13-call"
	switch stopped {
	case "":
	case "relay":
		return g1.NewObservation(kind, []string{"relay-2 on worker-c did not become a candidate"}, nil)
	default:
		return g1.NewObservation(kind, nil, []string{"no call was placed: the transfer stopped at " + stopped})
	}
	r, err := judgeCheck(dir)
	switch {
	case err != nil:
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the call was not judged: %v", err)})
	case len(r.NotStarted) > 0:
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the call did not start: %q", r.NotStarted)})
	case r.CaseID != "M01" || !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "tap-lm-worker-c-pcap" }):
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the call is %s's, want M01's with a capture of worker-c's tap", r.CaseID)})
	case r.Verdict.Value == "FAIL":
		return g1.NewObservation(kind, []string{fmt.Sprintf("the call failed: %q", r.Verdict.Reasons)}, nil)
	case r.Verdict.Value != "PASS":
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the call is %s: %q", r.Verdict.Value, r.Verdict.Reasons)})
	}
	return g1.NewObservation(kind, nil, nil)
}
