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
			Granted: [2]int64{1, 1}, Generation: [2]int64{3, 3}, FilesBefore: hashes, FilesAfter: hashes}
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
		{"no record found", func(r *Retry) { r.Generation = [2]int64{} }, []runjson.JudgmentResult{"holds", "holds", "void"}},
		{"a file rewritten", func(r *Retry) { r.FilesAfter = map[string]string{"cdi": "1", "endpoint.json": "9"} }, []runjson.JudgmentResult{"holds", "holds", "fail"}},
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
