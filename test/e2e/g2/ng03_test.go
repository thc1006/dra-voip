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
	"maps"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// throughRun returns an NG03 run that holds: the offer and the delete
// of call k1 journaled with ok replies, and backend-relay counted them.
func throughRun() Through {
	a := accessRun()
	ts := a.Tables["worker-a"]
	for i := range ts {
		ts[i].Counters = maps.Clone(ts[i].Counters)
	}
	ts[installed].Counters["backend-relay"] = NftCounter{Handle: 10}
	ts[tested].Counters["backend-relay"] = NftCounter{Handle: 10, Packets: 6}
	a.Tables["worker-a"] = ts
	return Through{Access: a, CallID: "k1", OfferID: "r1", DeleteID: "r2", Records: []journal.Record{
		{Seq: 1, Kind: journal.Request, ID: "r1", CallID: "k1"}, {Seq: 2, Kind: journal.Reply, ID: "r1", CallID: "k1", Result: "ok"},
		{Seq: 3, Kind: journal.Request, ID: "r2", CallID: "k1"}, {Seq: 4, Kind: journal.Reply, ID: "r2", CallID: "k1", Result: "ok"}}}
}

func TestThroughGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Through)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Through) {}, "holds"},
		{"not sent", func(t *Through) { t.Unsent, t.Records = "no ngsend in the stage", nil }, "void"},
		{"no journal", func(t *Through) { t.Records = nil }, "fail"},
		{"delete not journaled", func(t *Through) { t.Records = t.Records[:2] }, "fail"},
		{"delete refused", func(t *Through) { t.Records[3].Result = "error" }, "fail"},
		{"reply of another request", func(t *Through) { t.Records[1].ID = "r9" }, "fail"},
		{"offer of another call", func(t *Through) { t.Records[0].CallID = "k9" }, "fail"},
		{"backend-relay still", func(t *Through) {
			ts := t.Tables["worker-a"]
			ts[tested].Counters["backend-relay"] = NftCounter{Handle: 10}
			t.Tables["worker-a"] = ts
		}, "fail"},
	} {
		th := throughRun()
		tc.change(&th)
		if o := ThroughGate(th); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
