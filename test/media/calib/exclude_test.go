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

package calib_test

import (
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// host is the first state of a rootless podman batch.
func host() calib.HostState {
	return calib.HostState{Bridge: bridgenf.State{Bridges: map[string]bridgenf.Flags{"podman1": {}}}}
}

func judgment(k judge.Kind, r judge.Result, key judge.Key) judge.Judgment {
	return judge.Judgment{Kind: k, Result: r, Reasons: []string{key.Reason("why")}}
}

func TestOverLoadGate(t *testing.T) {
	for _, c := range []struct {
		g    calib.Gate
		l    calib.Load
		want string
	}{
		{calib.Gate{Load1: 32}, calib.Load{LoadAvg1: 32, CPUSomeAvg10: 5}, ""},
		{calib.Gate{Load1: 32}, calib.Load{LoadAvg1: 1989.91, CPUSomeAvg10: 21.18},
			"precondition/host-load: load1 1989.91 before the capture, over the batch's start gate of 32, with CPU pressure some avg10 21.18"},
		{calib.Gate{Load1: 20}, calib.Load{LoadAvg1: 25},
			"precondition/host-load: load1 25 before the capture, over the batch's start gate of 20, with CPU pressure some avg10 0"},
		{calib.Gate{Load1: 32, Expired: true}, calib.Load{LoadAvg1: 31.5, CPUSomeAvg10: 2},
			"precondition/host-load: the wait for the batch's start gate of load1 32 ran out; load1 31.5 before the capture, with CPU pressure some avg10 2"},
	} {
		if why := calib.OverLoadGate(c.g, c.l); why != c.want {
			t.Errorf("OverLoadGate(%+v, %+v) = %q, want %q", c.g, c.l, why, c.want)
		}
	}
}

func TestExclusion(t *testing.T) {
	holds := []judge.Judgment{{Kind: judge.Packets, Result: judge.Holds}}
	natOn := host()
	natOn.Netns.NATChain = true
	flagOn := host()
	flagOn.Bridge.Bridges = map[string]bridgenf.Flags{"podman1": {IPTables: 1}}
	loaded := host()
	loaded.Bridge.BrNetfilterLoaded = true
	ctOn := host()
	ctOn.Netns.CTRules = true
	renamed := host()
	renamed.Bridge.Bridges = map[string]bridgenf.Flags{"podman2": {}}
	for _, tc := range []struct {
		name       string
		js         []judge.Judgment
		mismatched []int
		before     calib.HostState
		after      calib.HostState
		first      calib.HostState
		podman     bool
		want       []judge.Key
	}{
		{"included", holds, nil, host(), host(), host(), true, nil},
		{"a void that is not an exclusion", []judge.Judgment{judgment(judge.Pass, judge.Void, judge.ObservationCoverage)},
			nil, host(), host(), host(), true, nil},
		{"no injection event", []judge.Judgment{judgment(judge.InjectionPreconditions, judge.InjectionInvalid, judge.ObservationInjectionEvent)},
			nil, host(), host(), host(), true, []judge.Key{judge.ObservationInjectionEvent}},
		{"capture not whole", []judge.Judgment{judgment(judge.CaptureCompleteness, judge.Void, judge.ObservationCaptureMarkers)},
			nil, host(), host(), host(), true, []judge.Key{judge.ObservationCaptureMarkers}},
		{"clean call mismatch", holds, []int{3, 7}, host(), host(), host(), true, []judge.Key{judge.DerivationCleanMatch}},
		{"bad WAV", []judge.Judgment{judgment(judge.RecordingLength, judge.Void, judge.DerivationWAVStructure)},
			nil, host(), host(), host(), true, []judge.Key{judge.DerivationWAVStructure}},
		{"a leak", []judge.Judgment{judgment(judge.NegativeDelivery, judge.Fail, judge.Content(judge.NegativeDelivery))},
			nil, host(), host(), host(), true, []judge.Key{judge.Content(judge.NegativeDelivery)}},
		{"bad RTCP", []judge.Judgment{judgment(judge.RTCP, judge.Fail, judge.ContentRTCPHeader)},
			nil, host(), host(), host(), true, []judge.Key{judge.ContentRTCPHeader}},
		{"other than the first run", holds, nil, flagOn, flagOn, host(), false, []judge.Key{judge.PreconditionHostState}},
		{"changed during the run", holds, nil, host(), natOn, host(), false, []judge.Key{judge.ExecutionHostStateChange}},
		{"ct rules added during the run", holds, nil, host(), ctOn, host(), false, []judge.Key{judge.ExecutionHostStateChange}},
		// Each run makes its own podman network, which may get another name.
		{"the bridge under another name", holds, nil, renamed, renamed, host(), true, nil},
		{"br_netfilter loaded during the run", holds, nil, host(), loaded, host(), false, []judge.Key{judge.ExecutionHostStateChange}},
		{"podman with a NAT chain", holds, nil, natOn, natOn, natOn, true, []judge.Key{judge.PreconditionHostState}},
		{"docker with a NAT chain", holds, nil, natOn, natOn, natOn, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []judge.Key
			for _, r := range calib.Exclusion(tc.js, tc.mismatched, tc.before, tc.after, tc.first, tc.podman) {
				got = append(got, judge.KeyOf(r))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("reasons %v, want %v", got, tc.want)
			}
		})
	}
}
