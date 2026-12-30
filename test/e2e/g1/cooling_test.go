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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
		{"reset with a higher counter", Cooled{Reason: "CounterReset", Before: 2, After: 3, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: reset}, "void"},
		{"table made again", Cooled{Reason: "CounterReset", Remade: true, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: reset}, "holds"},
		{"table made again, available", Cooled{Reason: "CounterReset", Remade: true, Sent: at(12), Record: []events.Event{cooling, moved(40, "Cooling", "Available")}}, "fail"},
		{"table made again below the base", Cooled{Reason: "CounterReset", Remade: true, Before: 2, Sent: at(12), Record: []events.Event{cooling, moved(13, "Cooling", "Quarantined")}, Quarantines: reset}, "void"},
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

func TestCoolingAvailable(t *testing.T) {
	list := []byte(`{"items":[]}`)
	counted, uncounted, silent, unlisted := answered(), answered(), answered(), Scrapes{}
	counted.Texts["dra-voip-node-w"] = []byte(`dra_voip_node_blocks{state="Available"} 0` + "\n")
	delete(silent.Texts, "dra-voip-node-w")
	for _, tc := range []struct {
		name    string
		s       Scrapes
		list    []byte
		n       int
		want    runjson.JudgmentResult
		verdict runjson.VerdictValue
	}{
		{"counted as published", counted, list, 0, "holds", "PASS"},
		{"one more published", counted, list, 1, "fail", "FAIL"},
		{"no count in the scrape", uncounted, list, 0, "fail", "FAIL"},
		{"a running Pod did not answer", silent, list, 0, "fail", "FAIL"},
		{"no Pod was listed", unlisted, list, 0, "void", "INVALID"},
		{"the slices were not read", counted, nil, 0, "void", "INVALID"},
		{"the slices were cut", counted, []byte(`{"items":[`), 0, "void", "INVALID"},
	} {
		o := CoolingAvailable("w", tc.s, tc.list, tc.n)
		r := VariantRun{Observations: []Observation{NewObservation("cooling-inbound", nil, nil), o}}
		r.Judge()
		if o.Result != tc.want || r.Verdict.Value != tc.verdict {
			t.Errorf("%s: got %s %q and %s, want %s and %s", tc.name, o.Result, o.Reasons, r.Verdict.Value, tc.want, tc.verdict)
		}
	}
}

func TestAvailableBlocks(t *testing.T) {
	scrape := "# TYPE dra_voip_node_blocks gauge\n" + `dra_voip_node_blocks{state="Available"} 1` + "\n" + `dra_voip_node_blocks{state="Cooling"} 0` + "\n"
	for _, tc := range []struct {
		scrape string
		n      int
		want   string
	}{
		{scrape, 1, ""},
		{scrape, 0, "is 1, want 0"},
		{`dra_voip_node_blocks{state="Cooling"} 0` + "\n", 0, "no dra_voip_node_blocks"},
	} {
		err := AvailableBlocks([]byte(tc.scrape), tc.n)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("AvailableBlocks(%q, %d) = %v, want %q", tc.scrape, tc.n, err, tc.want)
		}
	}
}
