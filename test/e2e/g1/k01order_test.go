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
	leave       = `{"block":"b0","from":"Available","to":"Prepared"}`
	cooled      = `{"block":"b0","from":"Cooling","to":"Available"}`
	held        = `{"claim":"c3","error":"retry: BlockHeld: block b0 is held by claim c1","retry":true}`
	cooling     = `{"claim":"c3","error":"BlockNotAvailable: block b0 is Cooling"}`
	prepared    = `{"claim":"c3","cdiID":"dra.voip/endpoint=claim-c3"}`
	noTaint     = `{"devices":{"b0":"","b1":"dra.voip/state=Starting:NoSchedule"}}`
	cleaning    = `{"devices":{"b0":"dra.voip/state=Cleaning:NoSchedule","b1":""}}`
	seenNoTaint = `{"slice":"worker-a-6x7k","resourceVersion":"812","devices":{"b0":""}}`
	seenTaint   = `{"slice":"worker-a-6x7k","resourceVersion":"840","devices":{"b0":"dra.voip/state=Cleaning:NoSchedule"}}`
)

// round is a del round of b0 after its first publication: a publication
// read before b0 left Available and the slice it had then come after the
// commit, the waiter c3 is refused while b0 is held and Cooling, and
// prepared once b0 is published and seen without a taint again.
func round() []string {
	return []string{"publish-resources", noTaint, "slice-seen", seenNoTaint, "block-state", leave,
		"publish-resources", noTaint, "slice-seen", seenNoTaint, "prepare-result", held,
		"block-state", `{"block":"b0","from":"Starting","to":"Cleaning"}`, "publish-resources", cleaning, "slice-seen", seenTaint,
		"block-state", `{"block":"b0","from":"Cleaning","to":"Cooling"}`, "prepare-result", cooling,
		"block-state", cooled, "publish-resources", noTaint, "slice-seen", seenNoTaint,
		"prepare", `{"claims":["c3"]}`, "block-state", leave, "prepare-result", prepared}
}

func TestDelOrder(t *testing.T) {
	published, seen := round(), round()
	published[20], published[21] = "publish-resources", noTaint
	seen[20], seen[21] = "slice-seen", seenNoTaint
	for _, tc := range []struct {
		name   string
		record []events.Event
		want   runjson.JudgmentResult
		first  runjson.Reason
	}{
		{"refused until Available, published after", record(round()...), "holds", ""},
		{"published without a taint before Available", record(published...),
			"fail", "acceptance-limit/k01-del-order: publish-resources event 11 shows b0 without a taint before its commit to Available"},
		{"seen without a taint before Available", record(seen...),
			"fail", "acceptance-limit/k01-del-order: slice-seen event 11 shows b0 without a taint before its commit to Available"},
		{"published without a taint, never Available again", record("block-state", leave, "publish-resources", cleaning, "publish-resources", noTaint),
			"fail", "acceptance-limit/k01-del-order: publish-resources event 3 shows b0 without a taint before its commit to Available"},
		{"not published after Available", record(slices.Delete(round(), 24, 26)...),
			"void", "observation-requirement/k01-del-order: no publish-resources event after event 3 shows b0 with a taint and then without one"},
		{"Available at start is not the round's", record("block-state", cooled, "block-state", leave, "prepare-result", prepared,
			"prepare-result", held, "block-state", `{"block":"b0","from":"Starting","to":"Cooling"}`, "register", `{}`, "block-state", cooled),
			"fail", "acceptance-limit/k01-del-order: claim c3 was prepared in event 3, before b0 was Available again"},
		{"prepared, block not seen leaving Available", record("prepare-result", held, "prepare-result", prepared, "block-state", cooled),
			"void", "observation-requirement/k01-del-order: b0 never left Available"},
		{"block not seen leaving Available, taken by the waiter", record("block-state", `{"block":"b0","from":"Prepared","to":"Cleaning"}`,
			"block-state", cooled, "block-state", leave, "prepare-result", prepared),
			"void", "observation-requirement/k01-del-order: b0 was Prepared in event 1, and the record does not show it leave Available"},
		{"block not seen leaving Available, prepared while Cooling", record("block-state", `{"block":"b0","from":"Prepared","to":"Cleaning"}`,
			"block-state", `{"block":"b0","from":"Cleaning","to":"Cooling"}`, "prepare", `{"claims":["c3"]}`,
			"block-state", `{"block":"b0","from":"Cooling","to":"Prepared"}`, "prepare-result", prepared),
			"fail", "acceptance-limit/k01-del-order: claim c3 was prepared in event 5, before b0 was Available again"},
		{"refused for another reason", record("block-state", leave, "prepare-result", `{"claim":"c3","error":"claim c3 is not reserved for one Pod"}`),
			"void", `observation-requirement/k01-del-order: claim c3 was refused in event 2 by none of items 3 and 4: "claim c3 is not reserved for one Pod"`},
		{"never Available again", record("block-state", leave, "prepare-result", held),
			"void", "observation-requirement/k01-del-order: b0 left Available in event 1 and was not Available again"},
		{"prepared before Available, then a missing event", slices.Delete(record("block-state", leave, "prepare-result", prepared, "prepare-result", held, "block-state", cooled), 2, 3),
			"fail", "acceptance-limit/k01-del-order: claim c3 was prepared in event 2, before b0 was Available again"},
		{"Available again in a missing event, then prepared", slices.Delete(record("block-state", leave, "prepare-result", held, "block-state", cooled, "prepare-result", prepared), 2, 3),
			"void", "observation-requirement/k01-del-order: event 3 is missing from the record"},
		{"missing event", slices.Delete(record("block-state", leave, "prepare-result", held, "block-state", cooled), 1, 2),
			"void", "observation-requirement/k01-del-order: event 2 is missing from the record"},
	} {
		o := DelOrder(tc.record, "b0", "c3")
		var first runjson.Reason
		if len(o.Reasons) > 0 {
			first = o.Reasons[0]
		}
		if o.Result != tc.want || first != tc.first {
			t.Errorf("%s: got %s %q, want %s first %q", tc.name, o.Result, o.Reasons, tc.want, tc.first)
		}
	}
}
