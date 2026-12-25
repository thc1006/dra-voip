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
	bqCRD     = crdDir + "blockquarantines.yaml"
	msgFrozen = "a BlockQuarantine never changes"
	eventID   = "fedcba9876543210fedcba9876543210"
	// From printf '%s\0%s\0%s' worker-a ep-0cb72c033ccec166614dd336 $eventID | sha256sum.
	labEventHash = "e843727e68031e9c72a3e160f05eb6767afd6c9c3723a11689bf3f86fb6dfdd4"
)

func blockQuarantine() BlockQuarantine {
	return BlockQuarantine{
		TypeMeta:   metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "BlockQuarantine"},
		ObjectMeta: metav1.ObjectMeta{Name: "bq-" + labEventHash[:40]},
		Spec: BlockQuarantineSpec{
			Node: "worker-a", Block: labBlock(0).Name, EventID: eventID, Reason: "CoolingInbound",
			Epochs: []string{hex32}, OpenCallIDs: []string{"call-1"}, BlockState: "Cooling",
			ObservedAt: "2026-12-07T08:00:00Z",
		},
	}
}

func TestBlockQuarantineStructure(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tooLong, ok := field.ErrorTypeTooLong, field.ErrorType("")
	checkFields(t, bqCRD, blockQuarantine, []fieldCase{
		{"spec required", "spec", nil, field.ErrorTypeRequired, ""},
		{"node 253", "spec.node", long(253), ok, ""},
		{"empty node", "spec.node", "", field.ErrorTypeTooShort, ""},
		{"node 254", "spec.node", long(254), tooLong, ""},
		{"block 28", "spec.block", labBlock(0).Name + "0", tooLong, ""},
		{"event ID 33", "spec.eventID", long(33), tooLong, ""},
		{"event ID not hex", "spec.eventID", long(31) + "g", field.ErrorTypeInvalid, ""},
		{"no reason", "spec.reason", nil, field.ErrorTypeRequired, ""},
		{"256 epochs", "spec.epochs", list(t, 256, func(int) string { return hex32 }), ok, ""},
		{"257 epochs", "spec.epochs", list(t, 257, func(int) string { return hex32 }), field.ErrorTypeTooMany, ""},
		{"epoch 33", "spec.epochs", []any{long(33)}, tooLong, "spec.epochs[0]"},
		{"256 open calls", "spec.openCallIDs", list(t, 256, func(int) string { return long(256) }), ok, ""},
		{"257 open calls", "spec.openCallIDs", list(t, 257, func(int) string { return "c" }), field.ErrorTypeTooMany, ""},
		{"call id 257", "spec.openCallIDs", []any{long(257)}, tooLong, "spec.openCallIDs[0]"},
		{"block state 64", "spec.blockState", long(64), ok, ""},
		{"block state 65", "spec.blockState", long(65), tooLong, ""},
		{"observedAt 35", "spec.observedAt", "2026-12-07T08:00:00.123456789+08:00", ok, ""},
		{"observedAt 36", "spec.observedAt", "2026-12-07T08:00:00.123456789+08:000", tooLong, ""},
		{"observedAt not a time", "spec.observedAt", "now", field.ErrorTypeTypeInvalid, ""},
		{"no observedAt", "spec.observedAt", nil, field.ErrorTypeRequired, ""},
	})
}

func TestBlockQuarantineReasonEnum(t *testing.T) {
	var cases []fieldCase
	for _, r := range []string{"ForeignMachine", "TransferInit", "LocalStateUntrusted", "DuplicateIdentity", "LocalStateStale",
		"EpochRollback", "StartingAcrossBoot", "SharedClaim", "ForeignSocket", "CleaningEvidenceConflict", "CleaningDeadline",
		"CoolingInbound", "CounterReset", "UnplannedEnd", "WitnessDialog", "WitnessMismatch", "DrainReportConflict", "BootChange", "ForcedStop", "KamailioDistrusted"} {
		cases = append(cases, fieldCase{r, "spec.reason", r, "", ""})
	}
	// Each would match a Condition's reason.
	for _, r := range []string{"Other", "Cooling:Inbound,2_x", "foreignSocket", strings.Repeat("R", 64)} {
		cases = append(cases, fieldCase{r, "spec.reason", r, field.ErrorTypeNotSupported, ""})
	}
	checkFields(t, bqCRD, blockQuarantine, cases)
}

func TestBlockQuarantineImmutable(t *testing.T) {
	none := func(*BlockQuarantine) {}
	runRules(t, bqCRD, blockQuarantine, []ruleCase[BlockQuarantine]{
		{"same spec", none, none, msgFrozen, false},
		{"label added", none, func(b *BlockQuarantine) { b.Labels = map[string]string{"k": "v"} }, msgFrozen, false},
		{"node", none, func(b *BlockQuarantine) { b.Spec.Node = "worker-b" }, msgFrozen, true},
		{"block", none, func(b *BlockQuarantine) { b.Spec.Block = labBlock(1).Name }, msgFrozen, true},
		{"event", none, func(b *BlockQuarantine) { b.Spec.EventID = hex32 }, msgFrozen, true},
		{"reason", none, func(b *BlockQuarantine) { b.Spec.Reason = "CounterReset" }, msgFrozen, true},
		{"epoch added", none, func(b *BlockQuarantine) { b.Spec.Epochs = append(b.Spec.Epochs, eventID) }, msgFrozen, true},
		{"call removed", none, func(b *BlockQuarantine) { b.Spec.OpenCallIDs = nil }, msgFrozen, true},
		{"state", none, func(b *BlockQuarantine) { b.Spec.BlockState = "Starting" }, msgFrozen, true},
		{"time", none, func(b *BlockQuarantine) { b.Spec.ObservedAt = "2026-12-07T08:00:01Z" }, msgFrozen, true},
	})
}

func TestBlockQuarantineName(t *testing.T) {
	s := blockQuarantine().Spec
	if got, want := BlockQuarantineName(s.Node, s.Block, s.EventID, false), "bq-"+labEventHash[:40]; got != want {
		t.Errorf("short name %s, want %s", got, want)
	}
	if got, want := BlockQuarantineName(s.Node, s.Block, s.EventID, true), "bq-"+labEventHash; got != want {
		t.Errorf("long name %s, want %s", got, want)
	}
	node := strings.Repeat("n", 63) + "." + strings.Repeat("o", 63) + "." + strings.Repeat("d", 63) + "." + strings.Repeat("e", 61)
	for long, n := range map[bool]int{false: 43, true: 67} {
		if name := BlockQuarantineName(node, s.Block, s.EventID, long); len(name) != n {
			t.Errorf("long %v: %d characters, want %d", long, len(name), n)
		}
	}
}
