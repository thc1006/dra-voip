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
	"bytes"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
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
		record = append(record, events.Event{Seq: uint64(i + 1), Realtime: int64(i+1) * int64(time.Second), Kind: d.kind, Data: []byte(d.data)})
	}
	return Renamed{Old: "o", New: "n", Record: record, Last: time.Unix(4, 0), After: Held{
		Files:   map[string]string{"/var/run/cdi/dra.voip-claim-n.json": "s", "/var/lib/dra-voip/claims/n/endpoint.json": "e"},
		Revoked: map[string]state.ClaimEntry{"o": {Block: "b"}}}}
}

func unprepareOldFails(r *Renamed) {
	r.Record[2].Data = []byte(`{"claim":"o","error":"busy"}`)
}

// unprepareOldStuck leaves the Unprepare of the old claim, taken at 3 s,
// without an answer until the last look at 63 s.
func unprepareOldStuck(r *Renamed) {
	r.Record[2].Kind, r.Record[2].Data = "unprepare", []byte(`{"claims":["x","o"]}`)
	r.Record[5].Realtime, r.Last = int64(63*time.Second), time.Unix(63, 0)
	r.New, r.Left = "", "/var/run/cdi/dra.voip-claim-o.json"
}

func TestD02SequentialVerdict(t *testing.T) {
	r := renamed()
	unprepareOldFails(&r)
	if got := verdict(NoInherit(r)); got != "FAIL" {
		t.Errorf("every Unprepare of the old claim failed: %s, want FAIL", got)
	}
	r.Record = r.Record[:3]
	if got := verdict(NoInherit(r)); got != "INVALID" {
		t.Errorf("every Unprepare failed, in a record that ends early: %s, want INVALID", got)
	}
	stuck := renamed()
	unprepareOldStuck(&stuck)
	if got := verdict(NoInherit(stuck)); got != "FAIL" {
		t.Errorf("the Unprepare of the old claim not answered: %s, want FAIL", got)
	}
	r.New = r.Old
	if got := verdict(NoInherit(r)); got != "INVALID" {
		t.Errorf("every Unprepare failed, no new UID: %s, want INVALID", got)
	}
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
		{"a record that ends before the epoch of the new UID", func(r *Renamed) { r.Record = r.Record[:5] }, "void"},
		{"the same UID", func(r *Renamed) { r.New = "o" }, "void"},
		{"every Unprepare of the old UID failed", unprepareOldFails, "fail"},
		{"Unprepare of the old UID succeeded, then failed", func(r *Renamed) {
			r.Record = append(r.Record, events.Event{Seq: 7, Kind: "unprepare-result", Data: []byte(`{"claim":"o","error":"busy"}`)})
		}, "holds"},
		{"Unprepare of the old UID not answered", unprepareOldStuck, "fail"},
		{"Unprepare of the old UID not answered yet", func(r *Renamed) {
			unprepareOldStuck(r)
			r.Record[2].Realtime++
		}, "void"},
		{"Unprepare of the old UID not answered, in a record that ends early", func(r *Renamed) {
			unprepareOldStuck(r)
			r.Record = r.Record[:5]
		}, "void"},
		{"only another UID's Unprepare not answered", func(r *Renamed) {
			unprepareOldStuck(r)
			r.Record[2].Data = []byte(`{"claims":["x"]}`)
		}, "void"},
		{"the old spec still there, an empty record", func(r *Renamed) {
			r.Record, r.New, r.Left = nil, "", "/var/run/cdi/dra.voip-claim-o.json"
		}, "void"},
		{"the old spec still there, only the new UID's Unprepare succeeded", func(r *Renamed) {
			r.Record[2].Data = []byte(`{"claim":"n"}`)
			r.Left = "/var/run/cdi/dra.voip-claim-o.json"
		}, "void"},
		{"every Unprepare of the old UID failed, no time of the last look", func(r *Renamed) {
			unprepareOldFails(r)
			r.Last = time.Time{}
		}, "void"},
		{"only the new UID's Unprepare failed", func(r *Renamed) { r.Record[2].Data = []byte(`{"claim":"n","error":"busy"}`) }, "void"},
		{"no Unprepare of the old UID", func(r *Renamed) { r.Record[2].Kind = "unprepare" }, "void"},
		{"no Unprepare of the old UID, the old CDI ID", func(r *Renamed) {
			r.Record[2].Kind = "unprepare"
			r.Record[4].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-o"}`)
		}, "fail"},
		{"the old spec still there, every Unprepare failed", func(r *Renamed) {
			unprepareOldFails(r)
			r.New, r.Left = "", "/var/run/cdi/dra.voip-claim-o.json"
		}, "fail"},
		{"the old spec still there after its Unprepare", func(r *Renamed) { r.New, r.Left = "", "/var/run/cdi/dra.voip-claim-o.json" }, "fail"},
		{"the old spec still there, no Unprepare answered", func(r *Renamed) {
			r.Record[2].Kind = "unprepare"
			r.New, r.Left = "", "/var/run/cdi/dra.voip-claim-o.json"
		}, "void"},
		{"the old spec gone late, every Unprepare failed", func(r *Renamed) {
			unprepareOldFails(r)
			r.New, r.Left = "", "the spec, gone since,"
		}, "fail"},
		{"the old spec gone late", func(r *Renamed) { r.New, r.Left = "", "the spec, gone since," }, "void"},
		{"the old claim still there after its Unprepare", func(r *Renamed) { r.New, r.Left = "", "claim ep" }, "void"},
		{"the old claim still there, no Unprepare", func(r *Renamed) { r.New, r.Left, r.Record = "", "the claim", r.Record[:2] }, "void"},
		{"no epoch of the new UID", func(r *Renamed) { r.Record[5].Data = []byte(`{"claim":"n","result":"Revoked"}`) }, "void"},
		{"an event lost", func(r *Renamed) { r.Record = append(r.Record[:1], r.Record[2:]...) }, "void"},
		{"an event lost, the old CDI ID", func(r *Renamed) {
			r.Record[4].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-o"}`)
			r.Record = r.Record[1:]
		}, "fail"},
		{"an event lost, the old epoch", func(r *Renamed) {
			r.Record[5].Data = []byte(`{"claim":"n","result":"OK","epoch":"e1"}`)
			r.Record = append(r.Record[:2], r.Record[3:]...)
		}, "fail"},
		{"an event lost, the old UID not revoked", func(r *Renamed) {
			r.Record = append(r.Record[:3], r.Record[4:]...)
			r.After.Revoked = nil
		}, "fail"},
		{"no epoch of either UID", func(r *Renamed) { r.Record[1].Kind, r.Record[5].Kind = "register", "register" }, "void"},
		{"no epoch of the new UID, the old spec left", func(r *Renamed) {
			r.Record = r.Record[:5]
			r.After.Files["/var/run/cdi/dra.voip-claim-o.json"] = "s"
		}, "fail"},
		{"the Unprepare lost, the old UID not revoked", func(r *Renamed) {
			r.Record = append(r.Record[:2], r.Record[3:]...)
			r.After.Revoked = nil
			r.After.Files["/var/run/cdi/dra.voip-claim-o.json"] = "s"
		}, "void"},
		{"the new Prepare lost, no new spec", func(r *Renamed) {
			r.Record = append(r.Record[:4], r.Record[5:]...)
			delete(r.After.Files, "/var/run/cdi/dra.voip-claim-n.json")
		}, "void"},
		{"an event lost, the one Unprepare seen failed", func(r *Renamed) {
			unprepareOldFails(r)
			r.Record = append(r.Record[:3], r.Record[4:]...)
		}, "void"},
		{"old claim not seen gone", func(r *Renamed) { r.Unseen = errors.New("connection refused") }, "void"},
	} {
		r := renamed()
		tc.change(&r)
		if o := NoInherit(r); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// forced is claim n refused by item 3 while o holds b, by item 4 while b
// cools, and prepared once b is Available at 50 s; the node is sampled at
// 10 s and 40 s.
func forced() Forced {
	var record []events.Event
	for i, d := range []struct {
		at         int64
		kind, data string
	}{
		{1, "prepare-result", `{"claim":"n","error":"retry: BlockHeld: block b is held by claim o"}`},
		{2, "unprepare-result", `{"claim":"o"}`},
		{3, "block-state", `{"block":"b","from":"Starting","to":"Cleaning"}`},
		{4, "prepare-result", `{"claim":"n","error":"BlockNotAvailable: block b is Cooling"}`},
		{50, "block-state", `{"block":"b","from":"Cooling","to":"Available"}`},
		{51, "prepare-result", `{"claim":"n","cdiID":"dra.voip/endpoint=claim-n"}`},
	} {
		record = append(record, events.Event{Seq: uint64(i + 1), Realtime: d.at * int64(time.Second), Kind: d.kind, Data: []byte(d.data)})
	}
	sample := func(at int64) Sample {
		return Sample{At: at * int64(time.Second), Held: Held{Files: map[string]string{"/var/run/cdi/dra.voip-claim-o.json": "s"},
			Blocks: map[string]state.BlockRecord{"b": {State: "Cooling"}}}}
	}
	return Forced{Old: "o", New: "n", Block: "b", Written: "b", Record: record, Samples: []Sample{sample(10), sample(40)},
		Kubelet: []string{"prepare dynamic resources: ... BlockHeld: block b is held by claim o"}}
}

// neverAvailable takes the block's return and the Prepare after it from f;
// the last sample is at 200 s, and the record goes on past it.
func neverAvailable(f *Forced) {
	f.Record = f.Record[:5]
	f.Record[4] = events.Event{Seq: 5, Realtime: int64(201 * time.Second), Kind: "publish-resources", Data: []byte("{}")}
	f.Samples = append(f.Samples, Sample{At: int64(200 * time.Second)})
}

func TestD02ForcedVerdict(t *testing.T) {
	f := forced()
	neverAvailable(&f)
	if got := verdict(RejectUntilAvailable(f)); got != "FAIL" {
		t.Errorf("never Available again: %s, want FAIL", got)
	}
	f.Record[2] = f.Record[1]
	f.Record[2].Seq, f.Record[2].Data = 3, []byte(`{"claim":"o","error":"busy"}`)
	if r := RejectUntilAvailable(f).Reasons; !strings.Contains(string(r[0]), "after the Unprepare of claim o") {
		t.Errorf("never Available again after an Unprepare that succeeded, then failed: %q", r)
	}
	cut := f
	cut.Record = f.Record[:4]
	if got := verdict(RejectUntilAvailable(cut)); got != "INVALID" {
		t.Errorf("never Available again, in a record that ends early: %s, want INVALID", got)
	}
	f.Written = "b2"
	if got := verdict(RejectUntilAvailable(f)); got != "INVALID" {
		t.Errorf("never Available again, allocated another device: %s, want INVALID", got)
	}
}

// Two recorded kind runs, with the times of their first and last samples.
// The last sample has the new claim's spec. The node's record cut after any
// event is never a FAIL.
func TestForcedRecordCut(t *testing.T) {
	for _, tc := range []struct {
		log, block, old, new string
		first, last          int64
	}{
		{"d02-forced-1.log", "ep-661cc4947251c8302a53d845", "a5c4cd15-1cef-42c2-a78c-2a46d27fe9ff", "c876164e-af0f-4ac0-8a2e-2b5519c4c730", 1797184582, 1797184724},
		{"d02-forced-2.log", "ep-d7ebaf1e626572b8c7024e50", "7775a78e-4631-48ba-821a-752ebbf53828", "bc2af8b0-81bb-4e92-9c3f-1576e69e2c26", 1797479931, 1797480048},
	} {
		b, err := os.ReadFile(filepath.Join("testdata", tc.log))
		if err != nil {
			t.Fatal(err)
		}
		record, err := ReadEvents(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		prepared := Held{Files: map[string]string{path.Join(files.CDIDir, files.CDIFileName(tc.new)): "s"}}
		f := Forced{Old: tc.old, New: tc.new, Block: tc.block, Written: tc.block, Kubelet: []string{"BlockHeld: x"},
			Samples: []Sample{{At: tc.first * int64(time.Second)}, {At: tc.last * int64(time.Second), Held: prepared}}}
		for n := range len(record) + 1 {
			f.Record = record[:n]
			if got := verdict(RejectUntilAvailable(f)); got == "FAIL" || n == len(record) && got != "PASS" {
				t.Errorf("%s cut after event %d of %d: %s %q", tc.log, n, len(record), got, RejectUntilAvailable(f).Reasons)
			}
		}
	}
}

func TestRejectUntilAvailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Forced)
		want   runjson.JudgmentResult
	}{
		{"refused until Available", func(*Forced) {}, "holds"},
		{"a grant in flight after Available", func(f *Forced) {
			f.Samples = append(f.Samples, Sample{At: int64(50 * time.Second), Held: Held{Grants: map[string]state.Intent{"n": {}}}})
		}, "holds"},
		{"prepared while Cooling", func(f *Forced) { f.Record[3].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-n"}`) }, "fail"},
		{"prepared as another claim", func(f *Forced) { f.Record[5].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-o"}`) }, "fail"},
		{"a spec left by a refusal", func(f *Forced) { f.Samples[1].Files["/var/run/cdi/dra.voip-claim-n.json"] = "s" }, "fail"},
		{"a config left by a refusal", func(f *Forced) { f.Samples[0].Files["/var/lib/dra-voip/claims/n/endpoint.json"] = "e" }, "fail"},
		{"held after a refusal", func(f *Forced) { f.Samples[1].Blocks["b"] = state.BlockRecord{State: "Cooling", ClaimUID: "n"} }, "fail"},
		{"a grant intent after a refusal", func(f *Forced) { f.Samples[0].Grants = map[string]state.Intent{"n": {}} }, "fail"},
		{"allocated another device", func(f *Forced) { f.Written = "b2" }, "void"},
		{"Available before a Prepare", func(f *Forced) { f.Record[0].Kind, f.Record[3].Kind = "prepare", "prepare" }, "void"},
		{"never prepared", func(f *Forced) { f.Record = f.Record[:5] }, "void"},
		{"never Available again", neverAvailable, "fail"},
		{"a spec of the new claim, in a record that ends later", func(f *Forced) {
			f.Record = f.Record[:4]
			f.Record[3].Realtime = f.Samples[1].At
			f.Samples[1].Files["/var/run/cdi/dra.voip-claim-n.json"] = "s"
		}, "fail"},
		{"a spec of the new claim, in a record that ends earlier", func(f *Forced) {
			f.Record = f.Record[:4]
			f.Samples[1].Files["/var/run/cdi/dra.voip-claim-n.json"] = "s"
		}, "void"},
		{"never Available again 60 s after the Unprepare", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Realtime = int64(140 * time.Second)
		}, "fail"},
		{"never Available again, the Unprepare succeeded again just before the last sample", func(f *Forced) {
			neverAvailable(f)
			f.Record[3] = f.Record[1]
			f.Record[3].Seq, f.Record[3].Realtime = 4, int64(190*time.Second)
		}, "fail"},
		{"not yet Available again", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Realtime = int64(141 * time.Second)
		}, "void"},
		{"not yet Available again after an Unprepare that failed first", func(f *Forced) {
			neverAvailable(f)
			f.Record[2] = f.Record[1]
			f.Record[2].Seq, f.Record[2].Realtime = 3, int64(141*time.Second)
			f.Record[1].Data = []byte(`{"claim":"o","error":"busy"}`)
		}, "void"},
		{"every Unprepare of the old claim failed", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Data = []byte(`{"claim":"o","error":"busy"}`)
		}, "fail"},
		{"no Unprepare of the old claim", func(f *Forced) { f.Record = f.Record[:1] }, "void"},
		{"the Unprepare of the old claim not answered", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Kind, f.Record[1].Data = "unprepare", []byte(`{"claims":["o"]}`)
		}, "fail"},
		{"the Unprepare of the old claim not answered yet", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Kind, f.Record[1].Data = "unprepare", []byte(`{"claims":["o"]}`)
			f.Record[1].Realtime = int64(141 * time.Second)
		}, "void"},
		{"the Unprepare of the old claim not answered, in a record that ends early", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Kind, f.Record[1].Data = "unprepare", []byte(`{"claims":["o"]}`)
			f.Record = f.Record[:4]
		}, "void"},
		{"another claim's Unprepare not answered", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Kind, f.Record[1].Data = "unprepare", []byte(`{"claims":["x"]}`)
		}, "void"},
		{"the Unprepare succeeded, then failed, then the block came back", func(f *Forced) {
			f.Record[2].Kind, f.Record[2].Data = "unprepare-result", []byte(`{"claim":"o","error":"busy"}`)
		}, "holds"},
		{"never Available again, another claim's Unprepare", func(f *Forced) {
			neverAvailable(f)
			f.Record[1].Data = []byte(`{"claim":"x"}`)
		}, "void"},
		{"Available only before the Unprepare succeeded", func(f *Forced) {
			neverAvailable(f)
			f.Record[1], f.Record[2] = f.Record[2], f.Record[1]
			f.Record[1].Seq, f.Record[2].Seq = 2, 3
			f.Record[1].Data = []byte(`{"block":"b","from":"Cooling","to":"Available"}`)
		}, "fail"},
		{"refused by something else", func(f *Forced) { f.Record[3].Data = []byte(`{"claim":"n","error":"claim n: get: forbidden"}`) }, "void"},
		{"kubelet names neither reason", func(f *Forced) { f.Kubelet = []string{"claim not allocated"} }, "void"},
		{"no sample before Available", func(f *Forced) { f.Samples = nil }, "void"},
		{"an event lost", func(f *Forced) { f.Record[2].Seq = 9 }, "void"},
		{"prepared while Cooling, then an event lost", func(f *Forced) {
			f.Record[3].Data = []byte(`{"claim":"n","cdiID":"dra.voip/endpoint=claim-n"}`)
			f.Record = append(f.Record[:4], f.Record[5:]...)
		}, "fail"},
		{"a spec left by a refusal, then an event lost", func(f *Forced) {
			f.Record[3].Realtime = int64(20 * time.Second)
			f.Samples[0].Files["/var/run/cdi/dra.voip-claim-n.json"] = "s"
			f.Record = append(f.Record[:4], f.Record[5:]...)
		}, "fail"},
		{"Available again in a lost event, a spec after it", func(f *Forced) {
			f.Record = append(f.Record[:4], f.Record[5:]...)
			f.Samples[1].Files["/var/run/cdi/dra.voip-claim-n.json"] = "s"
		}, "void"},
	} {
		f := forced()
		tc.change(&f)
		if o := RejectUntilAvailable(f); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
