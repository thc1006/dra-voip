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

package g2

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// moved is block's state change from to.
func moved(block, from, to string) events.Event {
	b, _ := json.Marshal(map[string]string{"block": block, "from": from, "to": to})
	return events.Event{Kind: "block-state", Data: b}
}

// ready is the epoch-ready event of epoch on block.
func ready(epoch, block string) events.Event {
	b, _ := json.Marshal(map[string]string{"claim": "u1", "epoch": epoch, "block": block})
	return events.Event{Kind: "epoch-ready", Data: b}
}

func TestDrained(t *testing.T) {
	ended := func(reason string) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re"}, Spec: v1alpha1.RelayEpochSpec{Block: "b0", Epoch: "e1"},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: reason}}}
	}
	planned := []events.Event{moved("b0", "Starting", "Serving"), ready("e1", "b0"), moved("b1", "Available", "Quarantined"),
		moved("b0", "Serving", "Draining"), moved("b0", "Draining", "Cleaning"), {Kind: "prepare"},
		moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Available"), moved("b0", "Available", "Prepared")}
	// A later relay of b0 whose block retired after its drain.
	second := ended("PlannedEnd")
	second.Spec.Epoch = "e2"
	again := append(slices.Clone(planned), moved("b0", "Prepared", "Serving"), ready("e2", "b0"), moved("b0", "Serving", "Draining"),
		moved("b0", "Draining", "Cleaning"), moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Retired"))
	draining := ended("")
	draining.Status.Node.Phase = "Draining"
	other := []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b1"}}}
	for _, tc := range []struct {
		name        string
		re          v1alpha1.RelayEpoch
		record      []events.Event
		quarantines []v1alpha1.BlockQuarantine
		want        string // in the error; "" for none
	}{
		{name: "planned", re: ended("PlannedEnd"), record: planned, quarantines: other},
		{name: "unplanned", re: ended("UnplannedEnd"), record: planned, want: `is "Ended" for "UnplannedEnd"`},
		{name: "not ended", re: draining, record: planned, want: `is "Draining" for ""`},
		{name: "never draining", re: ended("PlannedEnd"), record: []events.Event{ready("e1", "b0"), moved("b0", "Serving", "Cleaning"),
			moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Available")}, want: "never went to Draining"},
		{name: "quarantined", re: ended("PlannedEnd"), record: []events.Event{ready("e1", "b0"), moved("b0", "Serving", "Draining"),
			moved("b0", "Draining", "Quarantined")}, want: "went from Draining to Quarantined"},
		{name: "still cooling", re: ended("PlannedEnd"), record: planned[:7], want: `went ["Draining to Cleaning" "Cleaning to Cooling"] after Draining`},
		{name: "retired", re: ended("PlannedEnd"), record: append(planned[:7:7], moved("b0", "Cooling", "Retired")), want: `"Cooling to Retired"] after Draining`},
		{name: "an earlier relay's drain", re: second, record: again, want: `"Cooling to Retired"] after Draining`},
		{name: "not ready", re: ended("PlannedEnd"), record: slices.Delete(slices.Clone(planned), 1, 2), want: "no epoch-ready of epoch e1"},
		{name: "quarantine object", re: ended("PlannedEnd"), record: planned, quarantines: []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q0"},
			Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "CleaningDeadline"}}}, want: "q0 names block b0 for CleaningDeadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Drained(tc.re, tc.record, tc.quarantines)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Drained() = %v, want %q", err, tc.want)
			}
		})
	}
}
