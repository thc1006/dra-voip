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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const rdCRD = crdDir + "relaydrains.yaml"

func relayDrain() RelayDrain {
	return RelayDrain{
		APIVersion: "dra.voip/v1alpha1", Kind: "RelayDrain",
		Name: "drain-1",
		Spec: RelayDrainSpec{Target: DrainTarget{Relay: RelayRef{Namespace: "relay-a", Name: "relay-1", UID: uid}},
			Requester: "kubernetes-admin", EndCalls: 1},
		Status: RelayDrainStatus{RelayNode: "worker-a", EndCalls: 1, Relays: []AskedRelay{{RelayEpoch: "re-1", EndCalls: 2}}, Conditions: []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue,
			LastTransitionTime: metav1.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), Reason: "Managed", Message: ""}}},
	}
}

func TestRelayDrainStructure(t *testing.T) {
	ok, invalid := field.ErrorType(""), field.ErrorTypeInvalid
	checkFields(t, rdCRD, relayDrain, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"no requester", "spec.requester", nil, field.ErrorTypeRequired, ""},
		{"empty requester", "spec.requester", "", field.ErrorTypeTooShort, ""},
		{"relay without UID", "spec.target.relay.uid", nil, field.ErrorTypeRequired, ""},
		{"empty relay namespace", "spec.target.relay.namespace", "", field.ErrorTypeTooShort, ""},
		{"empty relay name", "spec.target.relay.name", "", field.ErrorTypeTooShort, ""},
		{"empty relay UID", "spec.target.relay.uid", "", field.ErrorTypeTooShort, ""},
		{"empty node", "spec.target", map[string]any{"node": ""}, field.ErrorTypeTooShort, "spec.target.node"},
		{"node target", "spec.target", map[string]any{"node": "worker-a"}, ok, ""},
		{"no target", "spec.target", map[string]any{}, invalid, ""},
		{"both targets", "spec.target.node", "worker-a", invalid, "spec.target"},
		{"end calls -1", "spec.endCalls", int64(-1), invalid, ""},
		{"no status", "status", nil, ok, ""},
		{"no relay node", "status.relayNode", nil, ok, ""},
		{"relay node of 254", "status.relayNode", strings.Repeat("n", 254), field.ErrorTypeTooLong, ""},
		{"end calls recorded -1", "status.endCalls", int64(-1), invalid, ""},
		{"no relay asked", "status.relays", nil, ok, ""},
		{"asked relay without RelayEpoch", "status.relays.0.relayEpoch", nil, field.ErrorTypeRequired, ""},
		{"asked relay with an empty RelayEpoch", "status.relays.0.relayEpoch", "", field.ErrorTypeTooShort, ""},
		{"relay asked to stop only", "status.relays.0", map[string]any{"relayEpoch": "re-1", "force": true}, ok, ""},
		{"asked relay with end calls 0", "status.relays.0.endCalls", int64(0), invalid, ""},
		{"condition without reason", "status.conditions.0.reason", nil, field.ErrorTypeRequired, ""},
		{"condition status other", "status.conditions.0.status", "Maybe", field.ErrorTypeNotSupported, ""},
	})
}

func TestRelayDrainRules(t *testing.T) {
	none := func(*RelayDrain) {}
	force := func(d *RelayDrain) { d.Spec.Force = true }
	runRules(t, rdCRD, relayDrain, []ruleCase[RelayDrain]{
		{"same", none, none, "spec.target never changes", false},
		{"other relay UID", none, func(d *RelayDrain) { d.Spec.Target.Relay.UID = "other" }, "spec.target never changes", true},
		{"relay to node", none, func(d *RelayDrain) { d.Spec.Target = DrainTarget{Node: "worker-a"} }, "spec.target never changes", true},
		{"other requester", none, func(d *RelayDrain) { d.Spec.Requester = "other" }, "spec.requester never changes", true},
		{"end calls up", none, func(d *RelayDrain) { d.Spec.EndCalls = 2 }, "spec.endCalls only grows", false},
		{"end calls down", none, func(d *RelayDrain) { d.Spec.EndCalls = 0 }, "spec.endCalls only grows", true},
		{"forced", none, force, "spec.force only goes from false to true", false},
		{"unforced", force, func(d *RelayDrain) { d.Spec.Force = false }, "spec.force only goes from false to true", true},
	})
}

// A request stored with an empty target field before the CRD refused one
// still takes updates.
func TestRelayDrainStoredEmptyTarget(t *testing.T) {
	for name, target := range map[string]map[string]any{
		"relay": {"relay": map[string]any{"namespace": "", "name": "", "uid": ""}},
		"node":  {"node": ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := relayDrain()
			old, obj := toMap(t, &d), toMap(t, &d)
			set(old, "spec.target", target)
			set(obj, "spec.target", target)
			set(obj, "spec.force", true)
			if errs := validate(t, rdCRD, obj, old); len(errs) > 0 {
				t.Errorf("update of a stored request: %v", errs)
			}
		})
	}
}
