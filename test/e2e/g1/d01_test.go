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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestSameUID(t *testing.T) {
	const reply = `{"claims":{"c1":{"devices":[{"request_names":["endpoint"],"pool_name":"worker","device_name":"ep-1","cdi_device_ids":["dra.voip/endpoint=claim-c1"]}]}}}`
	hashes := map[string]string{"cdi": "1", "endpoint.json": "2"}
	retry := func() Retry {
		return Retry{UID: "c1", Replies: [][]byte{[]byte(reply), []byte(reply)}, Checkpoint: "dra.voip/endpoint=claim-c1",
			Committed: true, Granted: [2]int64{1, 1}, Generation: [2]int64{3, 3}, FilesBefore: hashes, FilesAfter: hashes}
	}
	for _, tc := range []struct {
		name   string
		change func(*Retry)
		want   []runjson.JudgmentResult
	}{
		{"the same answer", func(*Retry) {}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"another CDI ID", func(r *Retry) { r.Checkpoint = "dra.voip/endpoint=claim-c0" }, []runjson.JudgmentResult{"fail", "holds", "holds"}},
		{"a reply of another CDI ID", func(r *Retry) {
			b := []byte(strings.Replace(reply, "claim-c1", "claim-c0", 1))
			r.Replies = [][]byte{b, b}
		}, []runjson.JudgmentResult{"fail", "holds", "holds"}},
		{"no checkpoint", func(r *Retry) { r.Checkpoint = "" }, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"an error", func(r *Retry) { r.Replies[1] = []byte(`{"claims":{"c1":{"error":"BlockHeld: no"}}}`) }, []runjson.JudgmentResult{"fail", "holds", "holds"}},
		{"replies differ", func(r *Retry) { r.Replies[1] = append([]byte(reply), ' ') }, []runjson.JudgmentResult{"fail", "holds", "holds"}},
		{"a new grant", func(r *Retry) { r.Granted[1] = 2 }, []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{"a CAS", func(r *Retry) { r.Generation[1] = 4 }, []runjson.JudgmentResult{"holds", "holds", "fail"}},
		{"measured before the grant's commit", func(r *Retry) { r.Committed, r.Granted[0], r.Generation[0] = false, 0, 2 },
			[]runjson.JudgmentResult{"holds", "void", "void"}},
		{"no record found", func(r *Retry) { r.Generation = [2]int64{} }, []runjson.JudgmentResult{"holds", "holds", "void"}},
		{"a file rewritten", func(r *Retry) { r.FilesAfter = map[string]string{"cdi": "1", "endpoint.json": "9"} }, []runjson.JudgmentResult{"holds", "holds", "fail"}},
		{"Prepared again by kubelet", func(r *Retry) {
			r.Replies, r.Again, r.Sandboxes = nil, []string{"dra.voip/endpoint=claim-c1"}, [2]string{"s1", "s2"}
		}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"Prepared again with an error", func(r *Retry) {
			r.Replies, r.Again, r.Sandboxes = nil, []string{"error: BlockHeld: no"}, [2]string{"s1", "s2"}
		}, []runjson.JudgmentResult{"fail", "holds", "holds"}},
		{"Prepared again in the same sandbox", func(r *Retry) {
			r.Replies, r.Again, r.Sandboxes = nil, []string{"dra.voip/endpoint=claim-c1"}, [2]string{"s1", "s1"}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"Prepared again, sandboxes not seen", func(r *Retry) { r.Replies, r.Again = nil, []string{"dra.voip/endpoint=claim-c1"} }, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"not Prepared again", func(r *Retry) { r.Replies, r.Sandboxes = nil, [2]string{"s1", "s2"} }, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"Prepared again after the reply timed out", func(r *Retry) {
			r.Replies, r.Delayed, r.Hits, r.Failed = nil, true, 1, 1
			r.Again = []string{"dra.voip/endpoint=claim-c1", "dra.voip/endpoint=claim-c1"}
		}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"the relay started after the reply timed out", func(r *Retry) {
			r.Replies, r.Delayed, r.Hits, r.Failed = nil, true, 1, 1
			r.Again = []string{"dra.voip/endpoint=claim-c1", "dra.voip/endpoint=claim-c1"}
			r.Generation, r.Epochs = [2]int64{2, 3}, [2]int64{0, 1}
		}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"a CAS besides the relay's start", func(r *Retry) { r.Generation, r.Epochs = [2]int64{2, 4}, [2]int64{0, 1} },
			[]runjson.JudgmentResult{"holds", "holds", "fail"}},
		{"reply delay not hit", func(r *Retry) {
			r.Replies, r.Delayed, r.Failed = nil, true, 1
			r.Again = []string{"dra.voip/endpoint=claim-c1", "dra.voip/endpoint=claim-c1"}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"reply delayed, kubelet saw no failure", func(r *Retry) {
			r.Replies, r.Delayed, r.Hits = nil, true, 1
			r.Again = []string{"dra.voip/endpoint=claim-c1", "dra.voip/endpoint=claim-c1"}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"an event lost from the record", func(r *Retry) {
			r.Replies, r.Delayed, r.Hits, r.Failed, r.Gap = nil, true, 1, 1, true
			r.Again = []string{"dra.voip/endpoint=claim-c1", "dra.voip/endpoint=claim-c1"}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"reply delayed, Prepared once", func(r *Retry) {
			r.Replies, r.Delayed, r.Hits, r.Failed, r.Again = nil, true, 1, 1, []string{"dra.voip/endpoint=claim-c1"}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
	} {
		r := retry()
		tc.change(&r)
		var got []runjson.JudgmentResult
		for _, o := range SameUID(r) {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPreparedAgain(t *testing.T) {
	const ok = `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`
	r := record("prepare-result", `{"claim":"c1","error":"retry: not yet","retry":true}`, "prepare-result", ok,
		"prepare-result", ok, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/endpoint=claim-c2"}`, "prepare-result", ok,
		"prepare-result", `{"claim":"c1","error":"BlockHeld: no"}`)
	// Events 1 to 3 came before the sandbox was stopped.
	if got, want := PreparedAgain(r, "c1", 3), []string{"dra.voip/endpoint=claim-c1", "error: BlockHeld: no"}; !slices.Equal(got, want) {
		t.Errorf("after event 3: got %q, want %q", got, want)
	}
	if got := PreparedAgain(r, "c1", 6); len(got) != 0 {
		t.Errorf("after the last event: got %q, want none", got)
	}
}
