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

package judge_test

import (
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

const vmNote = "receiving VM: not covered"

// columns judges legs after the injection from 8 s with a 20 ms bound, on
// a whole bridge.
func columns(legs []rtp.Leg, block bool, txDropped int) []judge.Judgment {
	dDir := 20 * time.Millisecond
	bridge := func(need judge.Interval) []judge.Point {
		return []judge.Point{{ID: "bridge", Health: evidence.Assess(facts(true)), Need: need}}
	}
	arrival := judge.Column{Verdicts: judge.Arrival(legs, toB, inj, dDir),
		Points: bridge(judge.ArrivalInterval(inj.From, dDir, sec(20)))}
	var delivery *judge.Column
	if block {
		delivery = &judge.Column{Verdicts: judge.Delivery(legs, toRelay, judge.Sight{}, toB, inj),
			Points: bridge(judge.DeliveryInterval(inj.From, sec(20)))}
	}
	return judge.NegativeNetwork(dir, arrival, delivery, inj, txDropped)
}

// summary returns each judgment's kind, result and reasons.
func summary(js []judge.Judgment) [][]string {
	var out [][]string
	for _, j := range js {
		out = append(out, append([]string{string(j.Kind), string(j.Result)}, j.Reasons...))
	}
	return out
}

func TestNegativeNetwork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		legs  []rtp.Leg
		block bool
		want  [][]string
	}{
		{"port block, nothing after", pair(1, 7900, 7910), true, [][]string{
			{"negative-arrival", "holds"}, {"negative-delivery", "holds"}}},
		{"port block, in transit beyond the bound", pair(1, 7999, 8100), true, [][]string{
			{"negative-arrival", "fail", "acceptance-limit/d-dir: packets that break the rule: 1",
				"acceptance-limit/d-dir: in transit beyond the calibrated range: 1 of them reached the relay before E_min"},
			{"negative-delivery", "void", "observation-requirement/uncertain-packets: packets the rule cannot place: 1"}}},
		{"port block, a leak", pair(1, 8500, 8510), true, [][]string{
			{"negative-arrival", "fail", "acceptance-limit/d-dir: packets that break the rule: 1"},
			{"negative-delivery", "fail", "content/negative-delivery: packets that break the rule: 1"}}},
		{"port block, a clean packet before the late one", append(pair(1, 7980, 7995), pair(2, 7999, 8100)...), true, [][]string{
			{"negative-arrival", "fail", "acceptance-limit/d-dir: packets that break the rule: 1",
				"acceptance-limit/d-dir: in transit beyond the calibrated range: 1 of them reached the relay before E_min"},
			{"negative-delivery", "void", "observation-requirement/uncertain-packets: packets the rule cannot place: 1"}}},
		{"port block, seen at the relay at E_min", pair(1, 8000, 8100), true, [][]string{
			{"negative-arrival", "fail", "acceptance-limit/d-dir: packets that break the rule: 1"},
			{"negative-delivery", "void", "observation-requirement/uncertain-packets: packets the rule cannot place: 1"}}},
		{"relay stop", pair(1, 7999, 8100), false, [][]string{
			{"negative-arrival", "fail", "acceptance-limit/d-dir: packets that break the rule: 1"}}},
	} {
		js := columns(tc.legs, tc.block, 0)
		if got := summary(js); !slices.EqualFunc(got, tc.want, slices.Equal) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		for _, j := range js {
			if !slices.Equal(j.Notes, []string{vmNote}) {
				t.Errorf("%s: %s notes %q, want %q", tc.name, j.Kind, j.Notes, vmNote)
			}
		}
	}
}

// TestNegativeNetworkTxDropped notes on a fail that the bridge dropped
// packets on their way out, which may not have reached the UA.
func TestNegativeNetworkTxDropped(t *testing.T) {
	drop := "bridge tx_dropped rose by 2: the packets may not have reached the UA"
	js := columns(pair(1, 8500, 8510), true, 2)
	for _, j := range js {
		if !slices.Equal(j.Notes, []string{vmNote, drop}) {
			t.Errorf("%s: notes %q, want %q", j.Kind, j.Notes, []string{vmNote, drop})
		}
	}
	for _, j := range columns(pair(1, 7900, 7910), true, 2) {
		if !slices.Equal(j.Notes, []string{vmNote}) {
			t.Errorf("holds %s: notes %q, want %q", j.Kind, j.Notes, vmNote)
		}
	}
}
