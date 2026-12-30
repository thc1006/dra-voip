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

import (
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

const saCRD = crdDir + "setauthorities.yaml"

func setAuthority() SetAuthority {
	return SetAuthority{
		APIVersion: "dra.voip/v1alpha1", Kind: "SetAuthority",
		Name: "set-1",
		Spec: SetAuthoritySpec{SetID: 1, Member: "udp:10.77.0.11:25001", Revision: 3, Term: 2, ClaimUID: uid, Epoch: hex32,
			Registered: true, Available: true, Candidate: true},
		Status: SetAuthorityStatus{Term: 2, Revision: 3, Incarnation: hex32, ReadBack: "Matched", Time: "2026-12-12T00:00:00Z",
			EndCalls: EndCallsStatus{EndCalls: 1, Epoch: hex32, Result: "Incomplete", Reason: "KamailioRestart", Ended: 2, Established: 1,
				Time: "2026-12-12T00:00:00Z"}},
	}
}

func TestSetAuthorityStructure(t *testing.T) {
	ok, invalid := field.ErrorType(""), field.ErrorTypeInvalid
	checkFields(t, saCRD, setAuthority, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"name not of a set", "metadata.name", "sa-1", invalid, ""},
		{"name set-0", "metadata.name", "set-0", invalid, ""},
		{"name 15", "metadata.name", "set-12345678901", field.ErrorTypeTooLong, ""},
		{"no member", "spec.member", nil, field.ErrorTypeRequired, ""},
		{"member not udp", "spec.member", "tcp:10.77.0.11:25001", invalid, ""},
		{"member without port", "spec.member", "udp:10.77.0.11", invalid, ""},
		{"member at port 65535", "spec.member", "udp:255.255.255.255:65535", ok, ""},
		{"member at port 65536", "spec.member", "udp:10.77.0.11:65536", invalid, ""},
		{"member at port 0", "spec.member", "udp:10.77.0.11:0", invalid, ""},
		{"member not an IP", "spec.member", "udp:999.1.1.1:25001", invalid, ""},
		{"member on every address", "spec.member", "udp:0.0.0.0:25001", invalid, ""},
		{"no revision", "spec.revision", nil, field.ErrorTypeRequired, ""},
		{"revision 0", "spec.revision", int64(0), invalid, ""},
		{"set id 0", "spec.setID", int64(0), invalid, ""},
		{"set id 2147483648", "spec.setID", int64(2147483648), invalid, ""},
		{"epoch not hex", "spec.epoch", hex32[:31] + "g", invalid, ""},
		{"claim UID 37", "spec.claimUID", uid + "0", field.ErrorTypeTooLong, ""},
		{"end calls -1", "spec.endCalls", int64(-1), invalid, ""},
		{"only the inventory's fields", "spec", map[string]any{"setID": int64(1), "member": "udp:10.77.0.11:25001", "revision": int64(1)}, ok, ""},
		{"no status", "status", nil, ok, ""},
		{"read-back other", "status.readBack", "Done", field.ErrorTypeNotSupported, ""},
		{"status without time", "status.time", nil, field.ErrorTypeRequired, ""},
		{"incarnation with a quote", "status.incarnation", `a"b`, invalid, ""},
		{"no end calls", "status.endCalls", nil, ok, ""},
		{"end calls 0", "status.endCalls.endCalls", int64(0), invalid, ""},
		{"end calls without epoch", "status.endCalls.epoch", nil, field.ErrorTypeRequired, ""},
		{"end calls result other", "status.endCalls.result", "Ended", field.ErrorTypeNotSupported, ""},
		{"end calls reason with a space", "status.endCalls.reason", "Kamailio restart", invalid, ""},
		{"end calls ended -1", "status.endCalls.ended", int64(-1), invalid, ""},
		{"end calls without time", "status.endCalls.time", nil, field.ErrorTypeRequired, ""},
	})
}

func TestSetAuthorityRules(t *testing.T) {
	const (
		msgName     = "the name of a SetAuthority is set- and its spec.setID"
		msgFixed    = "spec.setID and spec.member never change"
		msgDisabled = "spec.disabled only goes from false to true"
		msgRevision = "spec.revision grows with every change of the spec"
		msgTerm     = "spec.term never goes down"
		msgDrained  = "spec.drained does not go back to false within an epoch"
		msgEpoch    = "spec.epoch cannot be removed"
	)
	none := func(*SetAuthority) {}
	next := func(f func(*SetAuthority)) func(*SetAuthority) {
		return func(s *SetAuthority) { f(s); s.Spec.Revision++ }
	}
	drained := func(s *SetAuthority) { s.Spec.Drained = true }
	runRules(t, saCRD, setAuthority, []ruleCase[SetAuthority]{
		{"name of the set", nil, none, msgName, false},
		{"other name", nil, func(s *SetAuthority) { s.Name = "set-2" }, msgName, true},
		{"set id changed", none, next(func(s *SetAuthority) { s.Spec.SetID = 2; s.Name = "set-2" }), msgFixed, true},
		{"member changed", none, next(func(s *SetAuthority) { s.Spec.Member = "udp:10.77.0.12:25001" }), msgFixed, true},
		{"disabled", none, next(func(s *SetAuthority) { s.Spec.Disabled = true }), msgDisabled, false},
		{"enabled again", func(s *SetAuthority) { s.Spec.Disabled = true }, next(func(s *SetAuthority) { s.Spec.Disabled = false }), msgDisabled, true},
		{"same spec, same revision", none, none, msgRevision, false},
		{"change with a new revision", none, next(func(s *SetAuthority) { s.Spec.Candidate = false }), msgRevision, false},
		{"change without a new revision", none, func(s *SetAuthority) { s.Spec.Candidate = false }, msgRevision, true},
		{"status only", none, func(s *SetAuthority) { s.Status.Time = "2026-12-12T00:00:01Z" }, msgRevision, false},
		{"term up", none, next(func(s *SetAuthority) { s.Spec.Term = 3 }), msgTerm, false},
		{"term down", none, next(func(s *SetAuthority) { s.Spec.Term = 1 }), msgTerm, true},
		{"term dropped", none, next(func(s *SetAuthority) { s.Spec.Term = 0 }), msgTerm, true},
		{"drained", none, next(drained), msgDrained, false},
		{"undrained", drained, next(func(s *SetAuthority) { s.Spec.Drained = false }), msgDrained, true},
		{"undrained for a new epoch", drained, next(func(s *SetAuthority) { s.Spec.Drained, s.Spec.Epoch = false, eventID }), msgDrained, false},
		{"new epoch", none, next(func(s *SetAuthority) { s.Spec.Epoch = eventID }), msgEpoch, false},
		{"epoch removed", none, next(func(s *SetAuthority) { s.Spec.Epoch = "" }), msgEpoch, true},
		{"undrained by removing the epoch", drained, next(func(s *SetAuthority) { s.Spec.Drained, s.Spec.Epoch = false, "" }), msgEpoch, true},
	})
}
