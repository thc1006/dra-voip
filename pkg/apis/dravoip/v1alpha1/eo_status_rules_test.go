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

package v1alpha1

import "testing"

// Messages of the rules on the status.
const (
	msgGen       = "generation cannot go down unless writerIncarnation goes up"
	msgWriterUp  = "writerIncarnation cannot be removed or go down"
	msgPair      = "generation and writerIncarnation are set together"
	msgConflicts = "conflicts can only be appended"
	msgClean     = "a retired block stays in retiredBlocks, and clean only goes from true to false"
	msgToken     = "kamailioToken must be empty when the witness source is none and set otherwise"
	msgCounts    = "dialogs must be accepted plus establishing plus established when any of them is set"
	msgClosed    = "closedSetIDs must be empty when the witness source is none"
)

// gen sets the generation and writer incarnation; 0 leaves a field out.
func gen(g, w int64) func(*EndpointOwnership) {
	return func(e *EndpointOwnership) { e.Status.Generation, e.Status.WriterIncarnation = g, w }
}

func then(fs ...func(*EndpointOwnership)) func(*EndpointOwnership) {
	return func(e *EndpointOwnership) {
		for _, f := range fs {
			f(e)
		}
	}
}

func cleanFlag(c bool) func(*EndpointOwnership) {
	return func(e *EndpointOwnership) { e.Status.RetiredBlocks[0].Clean = c }
}

func TestEOStatusTransitions(t *testing.T) {
	none := func(*EndpointOwnership) {}
	owners2 := addOwner(transfer(2, "case-1"))
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"generation up", gen(5, 1), gen(6, 1), msgGen, false},
		{"generation down", gen(5, 1), gen(4, 1), msgGen, true},
		{"generation down after a transfer", then(owners2, gen(5, 1)), gen(1, 2), msgGen, false},
		{"generation down after a reenroll that skips", then(addOwner(owner(5, "reenroll")), gen(7, 1)), gen(1, 5), msgGen, false},
		{"generation removed", gen(5, 1), gen(0, 1), msgGen, true},
		{"first generation", gen(0, 0), gen(1, 1), msgGen, false},
		{"two steps: writer removed", gen(5, 1), gen(5, 0), msgWriterUp, true},
		{"two steps: writer lowered with the generation", then(owners2, gen(5, 2)), gen(1, 1), msgWriterUp, true},
		{"one step: writer raised to no owner", gen(5, 1), gen(1, 9), msgWriter, true},
		{"generation without writer", gen(0, 0), gen(1, 0), msgPair, true},
		{"writer without generation", gen(0, 0), gen(0, 1), msgPair, true},
		{"first witness request", func(e *EndpointOwnership) {
			e.Status = EndpointOwnershipStatus{}
		}, func(e *EndpointOwnership) { e.Status.WitnessRequest = WitnessRequest{Nonce: hex32} }, msgPair, false},
		{"whole status left out", none, func(e *EndpointOwnership) { e.Status = EndpointOwnershipStatus{} }, msgKeep, true},
		{"conflict appended", none, func(e *EndpointOwnership) {
			e.Status.Conflicts = append(e.Status.Conflicts, conflict(1))
		}, msgConflicts, false},
		{"conflict changed", none, func(e *EndpointOwnership) { e.Status.Conflicts[0].Reason = "other" }, msgConflicts, true},
		{"conflict removed", none, func(e *EndpointOwnership) { e.Status.Conflicts = nil }, msgConflicts, true},
		{"last of two conflicts removed", func(e *EndpointOwnership) {
			e.Status.Conflicts = append(e.Status.Conflicts, conflict(1))
		}, func(e *EndpointOwnership) { e.Status.Conflicts = e.Status.Conflicts[:1] }, msgConflicts, true},
		{"first conflict", func(e *EndpointOwnership) { e.Status.Conflicts = nil }, none, msgConflicts, false},
		{"clean true to false", retire, cleanFlag(false), msgClean, false},
		{"clean false to true", then(retire, cleanFlag(false)), cleanFlag(true), msgClean, true},
		{"retired block dropped from status", retire, func(e *EndpointOwnership) { e.Status.RetiredBlocks = nil }, msgClean, true},
		{"first retired block", none, retire, msgClean, false},
		{"active block in retiredBlocks", none, func(e *EndpointOwnership) {
			e.Status.RetiredBlocks = []RetiredBlock{{Name: e.Spec.Blocks[0].Name, Clean: true}}
		}, msgRetired, true},
	})
}

func TestEOWitnessToken(t *testing.T) {
	witness := func(source, token string) func(*EndpointOwnership) {
		return func(e *EndpointOwnership) { e.Status.Witness.Source, e.Status.Witness.KamailioToken = source, token }
	}
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"none without token", nil, witness("none", ""), msgToken, false},
		{"none with token", nil, witness("none", hex32), msgToken, true},
		{"kamailio with token", nil, witness("kamailio", hex32), msgToken, false},
		{"kamailio without token", nil, witness("kamailio", ""), msgToken, true},
		{"no witness", nil, func(e *EndpointOwnership) { e.Status.Witness = Witness{} }, msgToken, false},
	})
}

func TestEOWitnessClosedSets(t *testing.T) {
	closed := func(source, token string, ids ...int32) func(*EndpointOwnership) {
		return func(e *EndpointOwnership) {
			e.Status.Witness.Source, e.Status.Witness.KamailioToken = source, token
			e.Status.Witness.ClosedSetIDs = ids
		}
	}
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"none without closed sets", nil, closed("none", ""), msgClosed, false},
		{"none with a closed set", nil, closed("none", "", 1), msgClosed, true},
		{"kamailio with a closed set", nil, closed("kamailio", hex32, 1), msgClosed, false},
		{"kamailio without closed sets", nil, closed("kamailio", hex32), msgClosed, false},
	})
}

func TestEOWitnessCounts(t *testing.T) {
	count := func(c WitnessCount) func(*EndpointOwnership) {
		return func(e *EndpointOwnership) { e.Status.Witness.Counts = []WitnessCount{c} }
	}
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"dialogs only, as older writers send", nil, count(WitnessCount{Dialogs: 2}), msgCounts, false},
		{"dialogs of each state", nil, count(WitnessCount{Dialogs: 3, Accepted: 1, Establishing: 1, Established: 1}), msgCounts, false},
		{"ended dialogs only", nil, count(WitnessCount{TerminalOutstanding: 2}), msgCounts, false},
		{"more dialogs than states", nil, count(WitnessCount{Dialogs: 3, Established: 2}), msgCounts, true},
		{"fewer dialogs than states", nil, count(WitnessCount{Dialogs: 1, Accepted: 1, Established: 1}), msgCounts, true},
	})
}
