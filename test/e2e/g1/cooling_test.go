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

package g1

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// moved is block b0's state change from to at realtime s seconds.
func moved(s int64, from, to string) events.Event {
	b, _ := json.Marshal(map[string]string{"block": "b0", "from": from, "to": to})
	return events.Event{Kind: "block-state", Realtime: s * int64(time.Second), Data: b}
}

func TestCoolingInbound(t *testing.T) {
	cooling := moved(10, "Cleaning", "Cooling")
	inbound := []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "CoolingInbound"}}}
	reset := []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "CounterReset"}}}
	other := []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "CoolingInbound"}}}
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	for _, tc := range []struct {
		name string
		c    Cooled
		want string
	}{
		{"quarantined", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: inbound}, "holds"},
		{"available", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(12), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "fail"},
		{"other reason", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: reset}, "fail"},
		{"not counted", Cooled{Reason: "CoolingInbound", Before: 3, After: 3, Sent: at(12), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "void"},
		{"seen, not counted", Cooled{Reason: "CoolingInbound", Before: 3, After: 3, Seen: 100, Sent: at(12), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "fail"},
		{"sent before Cooling", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(9), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: inbound}, "void"},
		{"sent after Cooling", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(41), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "void"},
		{"never Cooling", Cooled{Reason: "CoolingInbound", Before: 0, After: 1, Sent: at(12), Record: []events.Event{moved(5, "Prepared", "Cleaning")}}, "void"},
		{"counter reset", Cooled{Reason: "CounterReset", Before: 2, After: 0, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: reset}, "holds"},
		{"reset taken for inbound", Cooled{Reason: "CounterReset", Before: 2, After: 0, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: inbound}, "fail"},
		{"reset of a zero counter", Cooled{Reason: "CounterReset", Before: 0, After: 0, Sent: at(12), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "void"},
		{"quiet", Cooled{Record: []events.Event{cooling, moved(40, "Cooling", "Available")}, Quarantines: other}, "holds"},
		{"quiet quarantined", Cooled{Record: []events.Event{cooling, moved(20, "Cooling", "Quarantined")}, Quarantines: inbound}, "fail"},
		{"quiet still Cooling", Cooled{Record: []events.Event{cooling}}, "fail"},
	} {
		tc.c.Block = "b0"
		if o := CoolingInbound(tc.c); string(o.Result) != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
