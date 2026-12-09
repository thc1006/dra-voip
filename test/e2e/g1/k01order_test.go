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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// record numbers the events kind and data from 1.
func record(kindData ...string) []events.Event {
	var out []events.Event
	for i := 0; i < len(kindData); i += 2 {
		out = append(out, events.Event{Seq: uint64(i/2 + 1), Kind: kindData[i], Data: json.RawMessage(kindData[i+1])})
	}
	return out
}

const (
	leave     = `{"block":"b0","from":"Available","to":"Prepared"}`
	cooled    = `{"block":"b0","from":"Cooling","to":"Available"}`
	held      = `{"claim":"c3","error":"retry: BlockHeld: block b0 is held by claim c1","retry":true}`
	cooling   = `{"claim":"c3","error":"BlockNotAvailable: block b0 is Cooling"}`
	prepared  = `{"claim":"c3","cdiID":"dra.voip/endpoint=claim-c3"}`
	published = "observation-requirement/k01-del-order: the record shows neither the devices given to PublishResources nor the slices the node watched, so event 7 cannot be ordered before b0 is published without a taint"
)

func TestDelOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record []events.Event
		want   runjson.JudgmentResult
		first  runjson.Reason
	}{
		{"refused until Available", record("register", `{}`, "block-state", leave, "prepare-result", held,
			"block-state", `{"block":"b0","from":"Starting","to":"Cleaning"}`, "block-state", `{"block":"b0","from":"Cleaning","to":"Cooling"}`,
			"prepare-result", cooling, "block-state", cooled, "prepare-result", prepared), "void", published},
		{"Available at start is not the round's", record("block-state", cooled, "block-state", leave, "prepare-result", prepared,
			"prepare-result", held, "block-state", `{"block":"b0","from":"Starting","to":"Cooling"}`, "register", `{}`, "block-state", cooled),
			"fail", "acceptance-limit/k01-del-order: claim c3 was prepared in event 3, before b0 was Available again"},
		{"refused for another reason", record("block-state", leave, "prepare-result", `{"claim":"c3","error":"claim c3 is not reserved for one Pod"}`),
			"void", `observation-requirement/k01-del-order: claim c3 was refused in event 2 by none of items 3 and 4: "claim c3 is not reserved for one Pod"`},
		{"never Available again", record("block-state", leave, "prepare-result", held),
			"void", "observation-requirement/k01-del-order: b0 left Available in event 1 and was not Available again"},
		{"missing event", slices.Delete(record("block-state", leave, "prepare-result", held, "block-state", cooled), 1, 2),
			"void", "observation-requirement/k01-del-order: event 2 is missing from the record"},
	} {
		o := DelOrder(tc.record, "b0", "c3")
		if o.Result != tc.want || len(o.Reasons) == 0 || o.Reasons[0] != tc.first {
			t.Errorf("%s: got %s %q, want %s first %q", tc.name, o.Result, o.Reasons, tc.want, tc.first)
		}
	}
}
