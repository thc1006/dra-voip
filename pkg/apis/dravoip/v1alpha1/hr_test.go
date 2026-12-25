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

const (
	hrCRD               = crdDir + "holderreleases.yaml"
	msgSpecNeverChanges = "the spec of a HolderRelease never changes"
)

func holderRelease() HolderRelease {
	return HolderRelease{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "HolderRelease"},
		ObjectMeta: metav1.ObjectMeta{Name: "hr-1"},
		Spec:       HolderReleaseSpec{Node: "worker-a", Block: labBlock(0).Name, ClaimUID: uid},
		Status:     HolderReleaseStatus{Result: "Refused", Reason: "the claim is still in the API"},
	}
}

func TestHolderReleaseStructure(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tooLong, ok := field.ErrorTypeTooLong, field.ErrorType("")
	checkFields(t, hrCRD, holderRelease, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"node 253", "spec.node", long(253), ok, ""},
		{"empty node", "spec.node", "", field.ErrorTypeTooShort, ""},
		{"node 254", "spec.node", long(254), tooLong, ""},
		{"no block", "spec.block", nil, field.ErrorTypeRequired, ""},
		{"block 28", "spec.block", labBlock(0).Name + "0", tooLong, ""},
		{"block not a device name", "spec.block", "ep-" + long(24)[:23] + "g", field.ErrorTypeInvalid, ""},
		{"claim UID 36", "spec.claimUID", long(36), ok, ""},
		{"empty claim UID", "spec.claimUID", "", field.ErrorTypeTooShort, ""},
		{"claim UID 37", "spec.claimUID", long(37), tooLong, ""},
		{"no claim UID", "spec.claimUID", nil, field.ErrorTypeRequired, ""},
		{"no status", "status", nil, ok, ""},
		{"cleared", "status.result", "Cleared", ok, ""},
		{"other result", "status.result", "Done", field.ErrorTypeNotSupported, ""},
		{"status without result", "status.result", nil, field.ErrorTypeRequired, ""},
		{"no reason", "status.reason", nil, ok, ""},
		{"reason 256", "status.reason", long(256), ok, ""},
		{"reason 257", "status.reason", long(257), tooLong, ""},
	})
}

func TestHolderReleaseSpecImmutable(t *testing.T) {
	none := func(*HolderRelease) {}
	runRules(t, hrCRD, holderRelease, []ruleCase[HolderRelease]{
		{"same spec", none, none, msgSpecNeverChanges, false},
		{"status written", func(h *HolderRelease) { h.Status = HolderReleaseStatus{} }, none, msgSpecNeverChanges, false},
		{"node", none, func(h *HolderRelease) { h.Spec.Node = "worker-b" }, msgSpecNeverChanges, true},
		{"block", none, func(h *HolderRelease) { h.Spec.Block = labBlock(1).Name }, msgSpecNeverChanges, true},
		{"claim", none, func(h *HolderRelease) { h.Spec.ClaimUID = "other" }, msgSpecNeverChanges, true},
	})
}

func TestHolderReleaseName(t *testing.T) {
	// From printf '%s\0%s\0%s' worker-a ep-0cb72c033ccec166614dd336 $uid | sha256sum.
	const want = "hr-b6c82b86b1824d18959f55e97ff38d7be4d1038d"
	s := holderRelease().Spec
	if got := HolderReleaseName(s.Node, s.Block, s.ClaimUID); got != want {
		t.Errorf("name %s, want %s", got, want)
	}
}
