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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func relayEpoch() RelayEpoch {
	return RelayEpoch{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "RelayEpoch"},
		ObjectMeta: metav1.ObjectMeta{Name: "re-" + hex32[:20] + hex32[:20]},
		Spec: RelayEpochSpec{
			Node: "worker-a", Block: labBlock(0).Name, ClaimUID: uid, PodUID: uid,
			Epoch: hex32, SetID: 1, Incarnation: 1,
		},
		Status: RelayEpochStatus{Node: RelayNodeStatus{Phase: "Starting"}},
	}
}

func TestRelayEpochStructure(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tooLong, ok := field.ErrorTypeTooLong, field.ErrorType("")
	checkFields(t, reCRD, relayEpoch, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"node 253", "spec.node", long(253), ok, ""},
		{"empty node", "spec.node", "", field.ErrorTypeTooShort, ""},
		{"node 254", "spec.node", long(254), tooLong, ""},
		{"block 28", "spec.block", labBlock(0).Name + "0", tooLong, ""},
		{"block not a device name", "spec.block", "ep-" + long(24)[:23] + "g", field.ErrorTypeInvalid, ""},
		{"empty claim UID", "spec.claimUID", "", field.ErrorTypeTooShort, ""},
		{"claim UID 37", "spec.claimUID", long(37), tooLong, ""},
		{"empty pod UID", "spec.podUID", "", field.ErrorTypeTooShort, ""},
		{"pod UID 37", "spec.podUID", long(37), tooLong, ""},
		{"epoch 33", "spec.epoch", long(33), tooLong, ""},
		{"epoch not hex", "spec.epoch", long(31) + "g", field.ErrorTypeInvalid, ""},
		{"no set id", "spec.setID", nil, field.ErrorTypeRequired, ""},
		{"set id 0", "spec.setID", int64(0), field.ErrorTypeInvalid, ""},
		{"set id 1", "spec.setID", int64(1), ok, ""},
		{"set id 2147483647", "spec.setID", int64(2147483647), ok, ""},
		{"set id 2147483648", "spec.setID", int64(2147483648), field.ErrorTypeInvalid, ""},
		{"no incarnation", "spec.incarnation", nil, field.ErrorTypeRequired, ""},
		{"drain deadline 35", "spec.drain", map[string]any{"deadline": "2026-12-07T08:00:00.123456789+08:00"}, ok, "spec.drain.deadline"},
		{"drain deadline not a time", "spec.drain", map[string]any{"deadline": "soon"}, field.ErrorTypeTypeInvalid, "spec.drain.deadline"},
		{"drain deadline 36", "spec.drain", map[string]any{"deadline": "2026-12-07T08:00:00.123456789+08:000"}, tooLong, "spec.drain.deadline"},
		{"phase other", "status.node.phase", "Other", field.ErrorTypeNotSupported, ""},
		{"node status without phase", "status.node.phase", nil, field.ErrorTypeRequired, ""},
		{"end reason 64", "status.node.endReason", long(64), ok, ""},
		{"end reason 65", "status.node.endReason", long(65), tooLong, ""},
		{"256 open calls", "status.node.openCallIDs", list(t, 256, func(int) string { return long(256) }), ok, ""},
		{"257 open calls", "status.node.openCallIDs", list(t, 257, func(int) string { return "c" }), field.ErrorTypeTooMany, ""},
		{"call id 257", "status.node.openCallIDs", []any{long(257)}, tooLong, "status.node.openCallIDs[0]"},
		{"evidence request 32", "status.node.evidenceRequest", hex32, ok, ""},
		{"evidence request 33", "status.node.evidenceRequest", long(33), tooLong, ""},
		{"evidence request not hex", "status.node.evidenceRequest", long(31) + "g", field.ErrorTypeInvalid, ""},
	})
}

const (
	msgOnlyDrain = "only spec.drain can change"
	msgForward   = "status.node.phase only moves forward"
)

func phase(p string) func(*RelayEpoch) {
	return func(r *RelayEpoch) { r.Status.Node.Phase = p }
}

func TestRelayEpochPhaseRank(t *testing.T) {
	order := []string{"Starting", "Serving", "Registrable", "Draining", "DrainComplete", "Quarantined", "Ended"}
	var cases []ruleCase[RelayEpoch]
	for i, from := range order {
		for j, to := range order {
			cases = append(cases, ruleCase[RelayEpoch]{from + " to " + to, phase(from), phase(to), msgForward, j < i})
		}
	}
	cases = append(cases,
		ruleCase[RelayEpoch]{"first node status", func(r *RelayEpoch) { r.Status = RelayEpochStatus{} }, phase("Starting"), msgForward, false},
		ruleCase[RelayEpoch]{"status removed", phase("Serving"), func(r *RelayEpoch) { r.Status = RelayEpochStatus{} }, msgKeep, true},
	)
	runRules(t, reCRD, relayEpoch, cases)

	// Only a client that writes status: {} can drop node and keep status.
	r := relayEpoch()
	obj := toMap(t, &r)
	obj["status"] = map[string]any{}
	if errs := validate(t, reCRD, obj, toMap(t, &r)); !ruleFailed(errs, msgForward) {
		t.Errorf("node status removed: got %v", errs)
	}
	// The first status.node after such a status.
	if errs := validate(t, reCRD, toMap(t, &r), obj); len(errs) > 0 {
		t.Errorf("first node status after status {}: %v", errs)
	}
}

func TestRelayEpochSpecImmutable(t *testing.T) {
	none := func(*RelayEpoch) {}
	runRules(t, reCRD, relayEpoch, []ruleCase[RelayEpoch]{
		{"drain requested", none, func(r *RelayEpoch) {
			r.Spec.Drain = Drain{Requested: true, Deadline: "2026-12-07T08:01:00Z", Force: true}
		}, msgOnlyDrain, false},
		{"node", none, func(r *RelayEpoch) { r.Spec.Node = "worker-b" }, msgOnlyDrain, true},
		{"block", none, func(r *RelayEpoch) { r.Spec.Block = labBlock(1).Name }, msgOnlyDrain, true},
		{"claim", none, func(r *RelayEpoch) { r.Spec.ClaimUID = "other" }, msgOnlyDrain, true},
		{"pod", none, func(r *RelayEpoch) { r.Spec.PodUID = "other" }, msgOnlyDrain, true},
		{"epoch", none, func(r *RelayEpoch) { r.Spec.Epoch = strings.Repeat("1", 32) }, msgOnlyDrain, true},
		{"set id", none, func(r *RelayEpoch) { r.Spec.SetID = 2 }, msgOnlyDrain, true},
		{"incarnation", none, func(r *RelayEpoch) { r.Spec.Incarnation = 2 }, msgOnlyDrain, true},
	})
}

func TestRelayEpochDrainOneWay(t *testing.T) {
	drain := func(d Drain) func(*RelayEpoch) { return func(r *RelayEpoch) { r.Spec.Drain = d } }
	const at, earlier, later = "2026-12-12T08:00:00Z", "2026-12-12T07:00:00+00:00", "2026-12-12T16:00:01+08:00"
	asked := Drain{Requested: true, Deadline: at}
	runRules(t, reCRD, relayEpoch, []ruleCase[RelayEpoch]{
		{"requested", drain(Drain{}), drain(asked), "spec.drain.requested does not go back to false", false},
		{"unrequested", drain(asked), drain(Drain{Deadline: at}), "spec.drain.requested does not go back to false", true},
		{"forced", drain(asked), drain(Drain{Requested: true, Deadline: at, Force: true}), "spec.drain.force does not go back to false", false},
		{"unforced", drain(Drain{Requested: true, Deadline: at, Force: true}), drain(asked), "spec.drain.force does not go back to false", true},
		{"deadline earlier", drain(asked), drain(Drain{Requested: true, Deadline: earlier}), "spec.drain.deadline does not move later", false},
		{"deadline later", drain(asked), drain(Drain{Requested: true, Deadline: later}), "spec.drain.deadline does not move later", true},
		{"deadline removed", drain(asked), drain(Drain{Requested: true}), "spec.drain.deadline does not move later", true},
		{"drain removed", drain(asked), drain(Drain{}), "spec.drain cannot be removed", true},
	})
}

func TestRelayEpochKamailioStatus(t *testing.T) {
	read := func() RelayEpoch {
		r := relayEpoch()
		r.Status.Kamailio = RelayKamailioStatus{Registered: true, Token: hex32, Dialogs: 2, SnapshotTime: "2026-12-12T00:00:00Z",
			Evidence: CleaningEvidence{Nonce: hex32, FirstToken: hex32, ReadTime: "2026-12-12T00:00:01Z", RemainingWaitMillis: 500,
				TokenStable: true, DBLoaded: true, OutOfCandidates: true, Profiles: 1, Unterminated: 1}}
		return r
	}
	ok, invalid := field.ErrorType(""), field.ErrorTypeInvalid
	checkFields(t, reCRD, read, []fieldCase{
		{"no kamailio", "status.kamailio", nil, ok, ""},
		{"token with a quote", "status.kamailio.token", `a"b`, invalid, ""},
		{"dialogs -1", "status.kamailio.dialogs", int64(-1), invalid, ""},
		{"snapshot time not a time", "status.kamailio.snapshotTime", "now", field.ErrorTypeTypeInvalid, ""},
		{"no evidence", "status.kamailio.evidence", nil, ok, ""},
		{"evidence without nonce", "status.kamailio.evidence.nonce", nil, field.ErrorTypeRequired, ""},
		{"nonce not hex", "status.kamailio.evidence.nonce", hex32[:31] + "g", invalid, ""},
		{"evidence without tokenStable", "status.kamailio.evidence.tokenStable", nil, field.ErrorTypeRequired, ""},
		{"no first token", "status.kamailio.evidence.firstToken", nil, ok, ""},
		{"wait -1", "status.kamailio.evidence.remainingWaitMillis", int64(-1), invalid, ""},
		{"unterminated -1", "status.kamailio.evidence.unterminated", int64(-1), invalid, ""},
	})
	// The phase rule reads only status.node.
	r := read()
	if errs := validate(t, reCRD, toMap(t, &r), toMap(t, new(relayEpoch()))); len(errs) > 0 {
		t.Errorf("status.kamailio added: %v", errs)
	}
}
