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

func TestDrained(t *testing.T) {
	ended := func(reason string) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re"}, Spec: v1alpha1.RelayEpochSpec{Block: "b0"},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: reason}}}
	}
	planned := []events.Event{moved("b0", "Starting", "Serving"), moved("b1", "Available", "Quarantined"),
		moved("b0", "Serving", "Draining"), moved("b0", "Draining", "Cleaning"), {Kind: "prepare"},
		moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Available"), moved("b0", "Available", "Prepared")}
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
		{"planned", ended("PlannedEnd"), planned, other, ""},
		{"unplanned", ended("UnplannedEnd"), planned, nil, `is "Ended" for "UnplannedEnd"`},
		{"not ended", draining, planned, nil, `is "Draining" for ""`},
		{"never draining", ended("PlannedEnd"), []events.Event{moved("b0", "Serving", "Cleaning"),
			moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Available")}, nil, "never went to Draining"},
		{"quarantined", ended("PlannedEnd"), []events.Event{moved("b0", "Serving", "Draining"),
			moved("b0", "Draining", "Quarantined")}, nil, "went from Draining to Quarantined"},
		{"still cooling", ended("PlannedEnd"), planned[:6], nil, `went ["Draining to Cleaning" "Cleaning to Cooling"] after Draining`},
		{"retired", ended("PlannedEnd"), append(planned[:6:6], moved("b0", "Cooling", "Retired")), nil, `"Cooling to Retired"] after Draining`},
		{"quarantine object", ended("PlannedEnd"), planned, []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q0"},
			Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "CleaningDeadline"}}}, "q0 names block b0 for CleaningDeadline"},
	} {
		err := Drained(tc.re, tc.record, tc.quarantines)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
