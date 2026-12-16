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

const rlCRD = crdDir + "relays.yaml"

func relay() Relay {
	return Relay{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "Relay"},
		ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "relay-a"},
		Spec:       RelaySpec{NodeNames: []string{"worker-a", "worker-b"}},
		Status: RelayStatus{PodUID: uid, ClaimName: "relay-1-endpoint-x7k2p", Conditions: []metav1.Condition{{Type: RelayStopped,
			Status: metav1.ConditionTrue, LastTransitionTime: metav1.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), Reason: "PodFailed"}}},
	}
}

func TestRelayStructure(t *testing.T) {
	ok, invalid := field.ErrorType(""), field.ErrorTypeInvalid
	checkFields(t, rlCRD, relay, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"any node", "spec.nodeNames", nil, ok, ""},
		{"empty node", "spec.nodeNames.0", "", field.ErrorTypeTooShort, ""},
		{"node not a Node name", "spec.nodeNames.0", "Worker_a", invalid, ""},
		{"node name of 77 characters", "spec.nodeNames.0", strings.Repeat("worker-a.", 8) + "local", ok, ""},
		{"node name of 253 characters", "spec.nodeNames.0", strings.Repeat("a", 253), ok, ""},
		{"node name of 254 characters", "spec.nodeNames.0", strings.Repeat("a", 254), field.ErrorTypeTooLong, ""},
		{"same node twice", "spec.nodeNames.1", "worker-a", field.ErrorTypeDuplicate, ""},
		{"no status", "status", nil, ok, ""},
		{"condition without reason", "status.conditions.0.reason", nil, field.ErrorTypeRequired, ""},
	})
}

const (
	msgPodUID  = "status.podUID changes only once its Pod is in status.abortedPodUIDs"
	msgClaim   = "status.claimName changes only once its Pod is in status.abortedPodUIDs"
	msgAborted = "status.abortedPodUIDs can only be appended"
	msgDot     = "a Relay's name has no dot, which the Pods of later starts add"
)

func TestRelayRules(t *testing.T) {
	none := func(*Relay) {}
	noStatus := func(r *Relay) { r.Status = RelayStatus{} }
	// voip-controller aborts the Pod: its UID moves to aborted.
	abort := func(r *Relay) {
		r.Status.AbortedPodUIDs, r.Status.PodUID, r.Status.ClaimName = []string{r.Status.PodUID}, "", ""
	}
	runRules(t, rlCRD, relay, []ruleCase[Relay]{
		{"same", none, none, "spec never changes", false},
		{"other nodes", none, func(r *Relay) { r.Spec.NodeNames = []string{"worker-a"} }, "spec never changes", true},
		{"any node", none, func(r *Relay) { r.Spec.NodeNames = nil }, "spec never changes", true},
		{"pod UID written", noStatus, none, msgPodUID, false},
		{"other pod UID", none, func(r *Relay) { r.Status.PodUID = "other" }, msgPodUID, true},
		{"pod UID removed", none, func(r *Relay) { r.Status.PodUID = "" }, msgPodUID, true},
		{"status removed with its pod UID", none, noStatus, msgPodUID, true},
		{"pod aborted", none, abort, msgPodUID, false},
		{"next pod", abort, func(r *Relay) { r.Status.PodUID, r.Status.ClaimName = "next", "next-claim" }, msgPodUID, false},
		{"other pod aborted, pod UID changed", none, func(r *Relay) { r.Status.AbortedPodUIDs, r.Status.PodUID = []string{"other"}, "next" }, msgPodUID, true},
		{"claim written", noStatus, none, msgClaim, false},
		{"other claim", none, func(r *Relay) { r.Status.ClaimName = "other" }, msgClaim, true},
		{"claim removed", none, func(r *Relay) { r.Status.ClaimName = "" }, msgClaim, true},
		{"status removed with its claim", none, noStatus, msgClaim, true},
		{"claim of the aborted pod removed", none, abort, msgClaim, false},
		{"other pod aborted, claim changed", none, func(r *Relay) { r.Status.AbortedPodUIDs, r.Status.ClaimName = []string{"other"}, "next-claim" }, msgClaim, true},
		{"abort appended", abort, func(r *Relay) { r.Status.AbortedPodUIDs = append(r.Status.AbortedPodUIDs, "next") }, msgAborted, false},
		{"abort removed", abort, func(r *Relay) { r.Status.AbortedPodUIDs = nil }, msgAborted, true},
		{"abort changed", abort, func(r *Relay) { r.Status.AbortedPodUIDs[0] = "other" }, msgAborted, true},
		{"status removed with its aborted pods", abort, noStatus, msgAborted, true},
	})
}

func TestRelayNameWithoutDot(t *testing.T) {
	runRules(t, rlCRD, relay, []ruleCase[Relay]{
		{"plain name", nil, func(*Relay) {}, msgDot, false},
		{"dotted name", nil, func(r *Relay) { r.Name = "relay-1.2" }, msgDot, true},
	})
}
