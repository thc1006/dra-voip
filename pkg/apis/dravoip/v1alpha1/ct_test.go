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

const ctCRD = crdDir + "controlterms.yaml"

func controlTerm() ControlTerm {
	return ControlTerm{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "ControlTerm"},
		ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"},
		Spec:       ControlTermSpec{Term: 2, Recovery: Recovery{UID: "uid-1", Term: 1, Nonce: "n-1"}},
		Status: ControlTermStatus{FenceAck: FenceAck{Term: 2, Incarnation: hex32, Time: "2026-12-12T00:00:00Z"},
			Admission: "Closed", AdmissionReason: "the local record is lost", CommittedTerm: 3, Incarnation: hex32},
	}
}

func TestControlTermStructure(t *testing.T) {
	ok, invalid := field.ErrorType(""), field.ErrorTypeInvalid
	checkFields(t, ctCRD, controlTerm, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"no term", "spec.term", nil, field.ErrorTypeRequired, ""},
		{"term 0", "spec.term", int64(0), ok, ""},
		{"term -1", "spec.term", int64(-1), invalid, ""},
		{"term 2^53", "spec.term", int64(1) << 53, invalid, ""},
		{"no recovery", "spec.recovery", nil, ok, ""},
		{"recovery without uid", "spec.recovery.uid", nil, ok, ""},
		{"recovery uid empty", "spec.recovery.uid", "", field.ErrorTypeTooShort, ""},
		{"recovery uid 36", "spec.recovery.uid", strings.Repeat("a", 36), ok, ""},
		{"recovery uid 37", "spec.recovery.uid", strings.Repeat("a", 37), field.ErrorTypeTooLong, ""},
		{"recovery without nonce", "spec.recovery.nonce", nil, field.ErrorTypeRequired, ""},
		{"recovery without term", "spec.recovery.term", nil, field.ErrorTypeRequired, ""},
		{"nonce empty", "spec.recovery.nonce", "", field.ErrorTypeTooShort, ""},
		{"nonce 64", "spec.recovery.nonce", strings.Repeat("a", 64), ok, ""},
		{"nonce 65", "spec.recovery.nonce", strings.Repeat("a", 65), field.ErrorTypeTooLong, ""},
		{"nonce with a quote", "spec.recovery.nonce", `a"b`, invalid, ""},
		{"recovery term -1", "spec.recovery.term", int64(-1), invalid, ""},
		{"recovery term 2^53", "spec.recovery.term", int64(1) << 53, invalid, ""},
		{"no status", "status", nil, ok, ""},
		{"ack without time", "status.fenceAck.time", nil, field.ErrorTypeRequired, ""},
		{"ack time not a time", "status.fenceAck.time", "now", field.ErrorTypeTypeInvalid, ""},
		{"incarnation 33", "status.fenceAck.incarnation", hex32 + "0", field.ErrorTypeTooLong, ""},
		{"incarnation with a quote", "status.fenceAck.incarnation", `a"b`, invalid, ""},
		{"ack term -1", "status.fenceAck.term", int64(-1), invalid, ""},
		{"closed unconfirmed", "status.admission", "ClosedUnconfirmed", ok, ""},
		{"unknown", "status.admission", "Unknown", ok, ""},
		{"admission other", "status.admission", "Half", field.ErrorTypeNotSupported, ""},
		{"reason 256", "status.admissionReason", strings.Repeat("a", 256), ok, ""},
		{"reason 257", "status.admissionReason", strings.Repeat("a", 257), field.ErrorTypeTooLong, ""},
		{"reason with a newline", "status.admissionReason", "a\nb", invalid, ""},
		{"committed term -1", "status.committedTerm", int64(-1), invalid, ""},
		{"committed term 2^53", "status.committedTerm", int64(1) << 53, invalid, ""},
		{"no incarnation", "status.incarnation", nil, ok, ""},
		{"status incarnation 33", "status.incarnation", hex32 + "0", field.ErrorTypeTooLong, ""},
		{"status incarnation with a quote", "status.incarnation", `a"b`, invalid, ""},
	})
}

func TestControlTermTermNeverDown(t *testing.T) {
	const msg = "spec.term never goes down"
	term := func(n int64) func(*ControlTerm) { return func(c *ControlTerm) { c.Spec.Term = n } }
	runRules(t, ctCRD, controlTerm, []ruleCase[ControlTerm]{
		{"same", term(2), term(2), msg, false},
		{"up by 1", term(2), term(3), msg, false},
		{"up by 2", term(2), term(4), msg, false},
		{"down", term(2), term(1), msg, true},
	})
}
