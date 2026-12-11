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
	"maps"
	"net/netip"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestAnalysisInput(t *testing.T) {
	in := AnalysisInput("run", baseline.Item{CaseID: "selftest", Variant: "1"}, oracle.Params{})
	var points []string
	for _, p := range in.Points {
		points = append(points, p.ID+" "+p.Path)
	}
	want := []string{"tap-lm-cp capture/tap-lm-cp.pcap", "tap-lm-worker-a capture/tap-lm-worker-a.pcap",
		"tap-lm-worker-b capture/tap-lm-worker-b.pcap", "tap-lm-ua-1 capture/tap-lm-ua-1.pcap", "tap-lm-ua-2 capture/tap-lm-ua-2.pcap"}
	if !slices.Equal(points, want) {
		t.Errorf("points %q, want %q", points, want)
	}
	hosts := map[string]string{"ua-a": "tap-lm-ua-1", "ua-b": "tap-lm-ua-2", "ua-c": "tap-lm-ua-1", "ua-d": "tap-lm-ua-2",
		"relay-1": "tap-lm-worker-a", "relay-2": "tap-lm-worker-b"}
	if !maps.Equal(in.HostPoints, hosts) {
		t.Errorf("host points %v, want %v", in.HostPoints, hosts)
	}
	if in.Dir != "run" || in.Item.CaseID != "selftest" {
		t.Errorf("dir %q, item %+v", in.Dir, in.Item)
	}
}

// TestAnalysisInputWrongIP judges the items whose relay-1 advertises a
// wrong address against that address, and other items against relay-1's
// own.
func TestAnalysisInputWrongIP(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		want            netip.Addr
	}{
		{"M20", "wrong-advertised-ip", g0a.WrongAdvertisedIP},
		{"T6", "wrong-ip-no-auto-rec", g0a.WrongAdvertisedIP},
		{"M20", "port-block", netip.MustParseAddr("10.77.0.11")},
	} {
		in := AnalysisInput("run", baseline.Item{CaseID: tc.caseID, Variant: tc.variant}, oracle.Params{})
		if r, err := in.Topology.Relay(1); err != nil || r.IP != tc.want {
			t.Errorf("%s %s: relay-1 %+v, %v; want %v", tc.caseID, tc.variant, r, err, tc.want)
		}
	}
}

func TestAnalyzeOutcome(t *testing.T) {
	failed := []judge.Judgment{{Kind: judge.SDP, Result: judge.Fail}}
	held := []judge.Judgment{{Kind: judge.SDP, Result: judge.Holds}}
	clockPart := lab.FinalVerdict{Parts: []lab.VerdictPart{{Name: "clock", Reasons: []string{"ua-1: no probe"}}}}
	steal := lab.FinalVerdict{Parts: []lab.VerdictPart{{Name: "post-run", Reasons: []string{"maintenance/steal-time: over 0.10"}}}}
	premise := runjson.Reason("execution/premise: clock part of the lab's verdict: ua-1: no probe")
	for _, tc := range []struct {
		name       string
		r          runjson.Run
		js         []judge.Judgment
		v          lab.FinalVerdict
		holds      bool
		reasons    []runjson.Reason
		notCounted []runjson.Reason
	}{
		{"holds", runjson.Run{}, failed, lab.FinalVerdict{}, true, nil, nil},
		{"failed part, a failure stands", runjson.Run{}, failed, clockPart, true, []runjson.Reason{premise}, nil},
		{"failed part", runjson.Run{}, held, clockPart, false, []runjson.Reason{premise}, []runjson.Reason{premise}},
		{"maintenance", runjson.Run{}, held, steal, false, []runjson.Reason{"maintenance/steal-time: over 0.10"},
			[]runjson.Reason{"maintenance/steal-time: over 0.10"}},
		{"bridge netfilter changed", runjson.Run{Lab: &runjson.Lab{BridgeNetfilter: runjson.BridgeNetfilterState{Changed: true}}}, failed,
			lab.FinalVerdict{}, false, []runjson.Reason{"execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run"},
			[]runjson.Reason{"execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run"}},
		{"check", runjson.Run{Purpose: "check"}, failed, lab.FinalVerdict{}, true, []runjson.Reason{checkRun}, nil},
	} {
		res := offline.Result{Seen: baseline.Seen{Judgments: tc.js}, Outcome: runjson.Outcome{Declared: "fail", Holds: true}}
		o := outcome(tc.r, res, tc.v)
		if o.Holds != tc.holds || !slices.Equal(o.Reasons, tc.reasons) || !slices.Equal(o.NotCounted, tc.notCounted) {
			t.Errorf("%s: %+v, want holds %v, reasons %q, notCounted %q", tc.name, o, tc.holds, tc.reasons, tc.notCounted)
		}
	}
}
