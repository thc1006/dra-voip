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

package g0b

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var testCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

func TestNetemTaps(t *testing.T) {
	relay, ua1, ua2 := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.21"), netip.MustParseAddr("10.77.0.22")
	for _, tc := range []struct {
		variant string
		purpose string
		want    []netemTap
	}{
		{"port-block", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}}},
		{"stop-relay", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}, {Tap: "lm-ua-1", UA: "ua-a", Src: relay, Dst: ua1, Port: 4000}}},
		{"port-block", "baseline", nil},
		{"stop-relay", "check", nil},
	} {
		it := &Item{Item: baseline.Item{CaseID: "M20", Variant: tc.variant, Query: true}, Purpose: runjson.Purpose(tc.purpose)}
		su, err := setupOf(it, topology.G0b(), testCall)
		if err != nil || !slices.Equal(su.netem, tc.want) {
			t.Errorf("%s %s: netem %+v, %v; want %+v", tc.variant, tc.purpose, su.netem, err, tc.want)
		}
	}
	if _, err := setupOf(&Item{Item: baseline.Item{CaseID: "M01"}, Purpose: "robustness"}, topology.G0b(), testCall); err == nil {
		t.Errorf("a robustness run of M01 has no error")
	}
}
