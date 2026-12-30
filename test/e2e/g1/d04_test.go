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
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// faulted is claim u whose first Prepare met an EIO at prepare/cdi-write
// and whose second paused before its commit with both files written.
func faulted() Faulted {
	const spec, config = "/var/run/cdi/dra.voip-claim-u.json", "/var/lib/dra-voip/claims/u/endpoint.json"
	in := state.Intent{Kind: state.IntentGrant, Body: state.IntentBody{Block: "b", ClaimUID: "u"}, CDISHA256: "s", EndpointSHA256: "e"}
	return Faulted{UID: "u", Point: "prepare/cdi-write", Action: "error", Failed: 1, Checkpoint: "dra.voip/endpoint=claim-u",
		Hits: 1, Pauses: 1, Last: time.Unix(3, 0),
		Record: []events.Event{{Seq: 1, Kind: "prepare-result", Data: []byte(`{"claim":"u","error":"fault at prepare/cdi-write: input/output error"}`)},
			{Seq: 2, Kind: "prepare-result", Data: []byte(`{"claim":"u","cdiID":"dra.voip/endpoint=claim-u"}`)}},
		Paused: Held{Files: map[string]string{spec: "s", config: "e"}, Grants: map[string]state.Intent{"u": in},
			Blocks: map[string]state.BlockRecord{"b": {State: "Available"}}},
		After: Held{Files: map[string]string{spec: "s", config: "e"}, Granted: map[string]state.ClaimEntry{"u": {Block: "b"}},
			Blocks: map[string]state.BlockRecord{"b": {State: "Starting", ClaimUID: "u", CDISHA256: "s", EndpointSHA256: "e"}}},
	}
}

func TestFilesFirst(t *testing.T) {
	type r = runjson.JudgmentResult
	other := []byte(`{"claim":"u","error":"BlockNotAvailable: block b is Cooling"}`)
	for _, tc := range []struct {
		name   string
		change func(*Faulted)
		want   []r
	}{
		{"files before the commit", func(*Faulted) {}, []r{"holds", "holds", "holds"}},
		{"first Prepare succeeded", func(f *Faulted) { f.Record[0].Data = f.Record[1].Data }, []r{"fail", "holds", "holds"}},
		{"first Prepare succeeded, no failure for kubelet", func(f *Faulted) {
			f.Record, f.Failed = f.Record[1:], 0
			f.Record[0].Seq = 1
		}, []r{"fail", "holds", "holds"}},
		{"first Prepare refused for another reason", func(f *Faulted) { f.Record[0].Data = other }, []r{"void", "holds", "holds"}},
		{"first Prepare refused for another reason, the second met the fault", func(f *Faulted) {
			f.Record = slices.Insert(f.Record, 0, events.Event{Seq: 1, Kind: "prepare-result", Data: other})
			f.Record[1].Seq, f.Record[2].Seq = 2, 3
		}, []r{"void", "holds", "holds"}},
		{"first Prepare met another fault point", func(f *Faulted) {
			f.Record[0].Data = []byte(`{"claim":"u","error":"fault at prepare/config-write: input/output error"}`)
		}, []r{"void", "holds", "holds"}},
		{"first Prepare refused for another reason, a container while paused", func(f *Faulted) {
			f.Record[0].Data, f.Containers = other, 1
		}, []r{"fail", "holds", "holds"}},
		{"a byte changed in the read back", func(f *Faulted) {
			f.Point, f.Action = "prepare/readback", "corrupt"
			f.Record[0].Data = []byte(`{"claim":"u","error":"/var/run/cdi/dra.voip-claim-u.json: read back SHA-256 a, want s"}`)
		}, []r{"holds", "holds", "holds"}},
		{"nothing read back to change", func(f *Faulted) {
			f.Point, f.Action = "prepare/readback", "corrupt"
			f.Record[0].Data = []byte(`{"claim":"u","error":"fault at prepare/readback: nothing read to corrupt"}`)
		}, []r{"void", "holds", "holds"}},
		{"kubelet saw no failure", func(f *Faulted) { f.Failed = 0 }, []r{"void", "holds", "holds"}},
		{"checkpoint of another claim", func(f *Faulted) { f.Checkpoint = "dra.voip/endpoint=claim-v" }, []r{"holds", "fail", "holds"}},
		{"never prepared", func(f *Faulted) {
			f.Record[1] = events.Event{Seq: 2, Realtime: int64(3 * time.Second), Kind: "external-lock", Data: []byte("{}")}
		}, []r{"holds", "fail", "holds"}},
		{"a record that ends at the refusal", func(f *Faulted) { f.Record = f.Record[:1] }, []r{"holds", "void", "holds"}},
		{"an empty record", func(f *Faulted) { f.Record = nil }, []r{"void", "void", "holds"}},
		{"an empty record, nothing in the checkpoint", func(f *Faulted) { f.Record, f.Checkpoint = nil, "" }, []r{"void", "void", "holds"}},
		{"nothing in the checkpoint", func(f *Faulted) { f.Checkpoint = "" }, []r{"holds", "fail", "holds"}},
		{"a checkpoint not read whole", func(f *Faulted) { f.Checkpoint, f.Unread = "", true }, []r{"holds", "void", "holds"}},
		{"a checkpoint not read whole, never prepared", func(f *Faulted) {
			f.Checkpoint, f.Unread = "", true
			f.Record[1] = events.Event{Seq: 2, Realtime: int64(3 * time.Second), Kind: "external-lock", Data: []byte("{}")}
		}, []r{"holds", "fail", "holds"}},
		{"an empty record, checkpoint of another claim", func(f *Faulted) {
			f.Record, f.Checkpoint = nil, "dra.voip/endpoint=claim-v"
		}, []r{"void", "fail", "holds"}},
		{"a container while paused", func(f *Faulted) { f.Containers = 1 }, []r{"fail", "holds", "holds"}},
		{"prepared again as another claim", func(f *Faulted) {
			f.Record = append(f.Record, events.Event{Seq: 3, Kind: "prepare-result", Data: []byte(`{"claim":"u","cdiID":"v"}`)})
		}, []r{"holds", "fail", "holds"}},
		{"config and its hash missing", func(f *Faulted) {
			delete(f.After.Files, "/var/lib/dra-voip/claims/u/endpoint.json")
			f.After.Blocks["b"] = state.BlockRecord{ClaimUID: "u", CDISHA256: "s"}
		}, []r{"holds", "fail", "holds"}},
		{"spec not as recorded", func(f *Faulted) { f.After.Files["/var/run/cdi/dra.voip-claim-u.json"] = "x" }, []r{"holds", "fail", "holds"}},
		{"config missing at the commit", func(f *Faulted) { delete(f.Paused.Files, "/var/lib/dra-voip/claims/u/endpoint.json") }, []r{"holds", "holds", "fail"}},
		{"Prepared before the commit", func(f *Faulted) { f.Paused.Blocks["b"] = state.BlockRecord{State: "Prepared", ClaimUID: "u"} }, []r{"holds", "holds", "fail"}},
		{"no grant intent while paused", func(f *Faulted) { f.Paused.Grants = nil }, []r{"holds", "holds", "void"}},
		{"files and intent hashes missing while paused", func(f *Faulted) { f.Paused.Files, f.Paused.Grants["u"] = nil, state.Intent{} }, []r{"holds", "holds", "void"}},
		{"fault point not hit", func(f *Faulted) { f.Hits = 0 }, []r{"void", "void", "void"}},
		{"never paused", func(f *Faulted) { f.Pauses = 0 }, []r{"void", "void", "void"}},
		{"an event lost", func(f *Faulted) { f.Record[1].Seq = 3 }, []r{"void", "void", "holds"}},
		{"first Prepare succeeded, then an event lost", func(f *Faulted) {
			f.Record[0].Data = f.Record[1].Data
			f.Record[1].Seq = 3
		}, []r{"fail", "void", "holds"}},
		{"first Prepare lost", func(f *Faulted) { f.Record = f.Record[1:] }, []r{"void", "void", "holds"}},
		{"second Prepare lost", func(f *Faulted) {
			f.Record[1] = events.Event{Seq: 3, Kind: "register", Data: []byte(`{}`)}
		}, []r{"void", "void", "holds"}},
		{"an event lost, then prepared as another claim", func(f *Faulted) {
			f.Record[1] = events.Event{Seq: 3, Kind: "prepare-result", Data: []byte(`{"claim":"u","cdiID":"v"}`)}
		}, []r{"void", "fail", "holds"}},
		{"an event lost, config missing at the commit", func(f *Faulted) {
			f.Record[1].Seq = 3
			delete(f.Paused.Files, "/var/lib/dra-voip/claims/u/endpoint.json")
		}, []r{"void", "void", "fail"}},
	} {
		f := faulted()
		tc.change(&f)
		var got []r
		for _, o := range FilesFirst(f) {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// verdict is Judge's verdict on obs.
func verdict(obs ...Observation) string {
	v := VariantRun{Observations: obs}
	v.Judge()
	return string(v.Verdict.Value)
}

func TestD04Verdict(t *testing.T) {
	granted := faulted()
	granted.Record, granted.Failed = granted.Record[1:], 0
	granted.Record[0].Seq = 1
	if got := verdict(FilesFirst(granted)...); got != "FAIL" {
		t.Errorf("the first Prepare succeeded: %s, want FAIL", got)
	}
	granted.Hits = 0
	if got := verdict(FilesFirst(granted)...); got != "INVALID" {
		t.Errorf("the fault point not hit: %s, want INVALID", got)
	}
	refused := faulted()
	refused.Record[0].Data = []byte(`{"claim":"u","error":"BlockNotAvailable: block b is Cooling"}`)
	if got := verdict(FilesFirst(refused)...); got != "INVALID" {
		t.Errorf("the first Prepare was refused for another reason: %s, want INVALID", got)
	}
}
