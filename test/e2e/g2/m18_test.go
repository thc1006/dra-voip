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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// accessRun returns a run of M18's worker variant that holds: worker-a's
// table kept its handle and media counter, the rules came and went, the
// gate and backend counters moved, and nothing got through.
func accessRun() Access {
	media := NftCounter{Handle: 4, Packets: 10}
	before := NftTable{Handle: 1, Chains: []string{"prerouting"}, Counters: map[string]NftCounter{"media-b1": media}}
	installed := NftTable{Handle: 1, Chains: []string{"prerouting", "input", "output"}, Counters: map[string]NftCounter{"media-b1": media,
		"gate-b1": {Handle: 7, Packets: 2}, "backend-syn": {Handle: 8, Packets: 1}, "backend-listener": {Handle: 9, Packets: 1}}}
	tested := NftTable{Handle: 1, Chains: installed.Chains, Counters: map[string]NftCounter{"media-b1": {Handle: 4, Packets: 12},
		"gate-b1": {Handle: 7, Packets: 3}, "backend-syn": {Handle: 8, Packets: 4}, "backend-listener": {Handle: 9, Packets: 3}}}
	removed := NftTable{Handle: 1, Chains: []string{"prerouting"}, Counters: map[string]NftCounter{"media-b1": {Handle: 4, Packets: 12}}}
	return Access{Tables: map[string][4]NftTable{"worker-a": {before, installed, tested, removed}, "worker-b": {before, installed, tested, removed}},
		Worker: "worker-a", Gate: "gate-b1", Pings: map[string]string{"control": "c1 d6:result4:ponge", "foreign": "timeout"},
		Connects:   map[string]string{"root": "timeout", "nobody": "timeout", "port-forward": "timeout"},
		KamailioIP: "10.77.0.10", KamailioSockets: []string{"10.77.0.10:5060", "0.0.0.0:41000"}, RouteSources: map[string]string{"10.77.0.11": "10.77.0.10"}}
}

func TestAccess(t *testing.T) {
	table := func(a *Access, w string, at int, f func(*NftTable)) {
		ts := a.Tables[w]
		ts[at].Counters = maps.Clone(ts[at].Counters)
		f(&ts[at])
		a.Tables[w] = ts
	}
	for _, tc := range []struct {
		name                                string
		change                              func(*Access)
		setup, gate, backend, listenerCheck runjson.JudgmentResult
	}{
		{"as it should", func(*Access) {}, "holds", "holds", "holds", "holds"},
		{"a socket of Kamailio elsewhere", func(a *Access) { a.KamailioSockets = append(a.KamailioSockets, "10.77.0.99:41001") }, "void", "holds", "holds", "holds"},
		{"no socket of Kamailio listed", func(a *Access) { a.KamailioSockets = nil }, "void", "holds", "holds", "holds"},
		{"socket on any address", func(a *Access) { a.KamailioSockets = append(a.KamailioSockets, "*:41000") }, "holds", "holds", "holds", "holds"},
		{"only worker-a listed", func(a *Access) { delete(a.Tables, "worker-b") }, "void", "holds", "holds", "holds"},
		{"no table listed", func(a *Access) { a.Tables = nil }, "void", "void", "void", "void"},
		{"no media counter before", func(a *Access) {
			table(a, "worker-b", beforeAccess, func(t *NftTable) { delete(t.Counters, "media-b1") })
		}, "void", "holds", "holds", "holds"},
		{"backend-syn not installed", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { delete(t.Counters, "backend-syn") })
		},
			"void", "holds", "holds", "holds"},
		{"output chain missing at install", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { t.Chains = []string{"prerouting", "input"} })
		},
			"void", "holds", "holds", "holds"},
		{"route from another source", func(a *Access) { a.RouteSources["10.77.0.12"] = "10.78.0.10" }, "void", "holds", "holds", "holds"},
		{"no route recorded", func(a *Access) { a.RouteSources = nil }, "void", "holds", "holds", "holds"},
		{"rules not installed", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { t.Chains = []string{"prerouting"} })
		},
			"void", "holds", "holds", "holds"},
		{"chain left", func(a *Access) {
			table(a, "worker-b", removed, func(t *NftTable) { t.Chains = []string{"prerouting", "output"} })
		},
			"void", "holds", "holds", "holds"},
		{"input chain left", func(a *Access) {
			table(a, "worker-b", removed, func(t *NftTable) { t.Chains = []string{"prerouting", "input"} })
		},
			"void", "holds", "holds", "holds"},
		{"table made again", func(a *Access) { table(a, "worker-b", removed, func(t *NftTable) { t.Handle = 2 }) }, "void", "holds", "holds", "holds"},
		{"media counter made again", func(a *Access) {
			table(a, "worker-a", removed, func(t *NftTable) { t.Counters["media-b1"] = NftCounter{Handle: 9, Packets: 12} })
		}, "void", "holds", "holds", "holds"},
		{"media counter went down", func(a *Access) {
			table(a, "worker-a", removed, func(t *NftTable) { t.Counters["media-b1"] = NftCounter{Handle: 4, Packets: 1} })
		}, "void", "holds", "holds", "holds"},
		{"counter reset quarantine", func(a *Access) {
			a.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "CounterReset"}}}
		}, "void", "holds", "holds", "holds"},
		{"other quarantine", func(a *Access) {
			a.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b2", Reason: "UnplannedEnd"}}}
		}, "holds", "holds", "holds", "holds"},
		{"no pong to Kamailio's address", func(a *Access) { a.Pings["control"] = "timeout" }, "holds", "fail", "holds", "holds"},
		{"reply to another address", func(a *Access) { a.Pings["foreign"] = "c2 d6:result4:ponge" }, "holds", "fail", "holds", "holds"},
		{"gate counter still", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["gate-b1"] = NftCounter{Handle: 7} })
		},
			"holds", "void", "holds", "holds"},
		{"connected as nobody", func(a *Access) { a.Connects["nobody"] = "connected" }, "holds", "holds", "fail", "holds"},
		{"no port-forward record", func(a *Access) { delete(a.Connects, "port-forward") }, "holds", "holds", "void", "holds"},
		{"no record of the control ping", func(a *Access) { delete(a.Pings, "control") }, "holds", "void", "holds", "holds"},
		{"no record of the other ping", func(a *Access) { delete(a.Pings, "foreign") }, "holds", "void", "holds", "holds"},
		{"gate counter as installed", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["gate-b1"] = NftCounter{Handle: 7, Packets: 2} })
		},
			"holds", "void", "holds", "holds"},
		{"two SYNs dropped", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["backend-syn"] = NftCounter{Handle: 8, Packets: 2} })
		}, "holds", "holds", "void", "holds"},
		{"echo came back", func(a *Access) { a.Echo = "hi" }, "holds", "holds", "holds", "fail"},
		{"listener counter still", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["backend-listener"] = NftCounter{Handle: 9} })
		}, "holds", "holds", "holds", "void"},
	} {
		a := accessRun()
		tc.change(&a)
		for _, c := range []struct {
			got  func(Access) g1.Observation
			want runjson.JudgmentResult
		}{{AccessSetup, tc.setup}, {GateSource, tc.gate}, {BackendUID, tc.backend}, {BackendListener, tc.listenerCheck}} {
			if o := c.got(a); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}
