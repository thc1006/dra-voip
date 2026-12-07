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

package g0b

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestOutcomes(t *testing.T) {
	out := Outcomes([]string{"lab-build", "needs-revert"}, []string{"precondition/needs-revert: run x", "precondition/needs-revert: y"})
	if len(out) != len(GateNames) {
		t.Fatalf("%d outcomes, want %d", len(out), len(GateNames))
	}
	g := lab.GatesRecord{Schema: lab.GatesSchema, RunID: "r", Names: GateNames, Gates: out}
	if err := g.Validate("", "r", GateNames, nil); err != nil {
		t.Fatal(err)
	}
	if out[0] != (lab.GateOutcome{Name: "lab-build", Ran: true, OK: true}) ||
		out[1] != (lab.GateOutcome{Name: "needs-revert", Ran: true, Reason: "precondition/needs-revert: run x; precondition/needs-revert: y"}) ||
		out[2] != (lab.GateOutcome{Name: "lab-snapshot-state"}) {
		t.Errorf("outcomes %+v", out[:3])
	}
}
