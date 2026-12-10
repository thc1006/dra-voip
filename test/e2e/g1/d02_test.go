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
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// renamed is claim ep as o, unprepared, and made again as n.
func renamed() Renamed {
	var record []events.Event
	for i, d := range []struct{ kind, data string }{
		{"prepare-result", `{"claim":"o","cdiID":"dra.voip/endpoint=claim-o"}`},
		{"authorize-result", `{"claim":"o","result":"OK","epoch":"e1"}`},
		{"unprepare-result", `{"claim":"o"}`},
		{"prepare-result", `{"claim":"n","error":"BlockNotAvailable: block b is Cooling"}`},
		{"prepare-result", `{"claim":"n","cdiID":"dra.voip/endpoint=claim-n"}`},
		{"authorize-result", `{"claim":"n","result":"OK","epoch":"e2"}`},
	} {
		record = append(record, events.Event{Seq: uint64(i + 1), Kind: d.kind, Data: []byte(d.data)})
	}
	return Renamed{Old: "o", New: "n", Record: record, After: Held{
		Files:   map[string]string{"/var/run/cdi/dra.voip-claim-n.json": "s", "/var/lib/dra-voip/claims/n/endpoint.json": "e"},
		Revoked: map[string]state.ClaimEntry{"o": {Block: "b"}}}}
}

func TestNoInherit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Renamed)
		want   runjson.JudgmentResult
	}{
		{"nothing inherited", func(*Renamed) {}, "holds"},
		{"the old CDI ID", func(r *Renamed) { r.Record[4].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-o"}`) }, "fail"},
		{"the old epoch", func(r *Renamed) { r.Record[5].Data = []byte(`{"claim":"n","result":"OK","epoch":"e1"}`) }, "fail"},
		{"the old spec left", func(r *Renamed) { r.After.Files["/var/run/cdi/dra.voip-claim-o.json"] = "s" }, "fail"},
		{"the old config left", func(r *Renamed) { r.After.Files["/var/lib/dra-voip/claims/o/endpoint.json"] = "e" }, "fail"},
		{"no new spec", func(r *Renamed) { delete(r.After.Files, "/var/run/cdi/dra.voip-claim-n.json") }, "fail"},
		{"old UID not revoked", func(r *Renamed) { r.After.Revoked = nil }, "fail"},
		{"the same UID", func(r *Renamed) { r.New = "o" }, "void"},
		{"no Unprepare of the old UID", func(r *Renamed) { r.Record[2].Data = []byte(`{"claim":"o","error":"busy"}`) }, "void"},
		{"no epoch of the new UID", func(r *Renamed) { r.Record[5].Data = []byte(`{"claim":"n","result":"Revoked"}`) }, "void"},
		{"an event lost", func(r *Renamed) { r.Record = append(r.Record[:1], r.Record[2:]...) }, "void"},
	} {
		r := renamed()
		tc.change(&r)
		if o := NoInherit(r); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
