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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestMachineSets(t *testing.T) {
	five := []string{"cp", "worker-a", "worker-b", "ua-1", "ua-2"}
	t4 := &Item{Item: baseline.Item{CaseID: "T4"}}
	for _, tc := range []struct {
		name  string
		call  g0a.Call
		it    *Item
		clock []string
	}{
		{"M01", m01, nil, []string{"ua-1", "ua-2"}},
		{"stopped relay", m01, t4, []string{"ua-1", "ua-2", "worker-a"}},
		{"both UAs on ua-1", g0a.Call{Caller: "ua-a", Callee: "ua-c", Duration: 20 * time.Second}, nil, []string{"ua-1"}},
		{"callee first", g0a.Call{Caller: "ua-b", Callee: "ua-a", Duration: 20 * time.Second}, nil, []string{"ua-2", "ua-1"}},
	} {
		s, err := MachineSets(lab.G0b(), topology.G0b(), tc.call, tc.it)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(s.Boot, five) || !slices.Equal(s.Steal, append([]string{"lab-host"}, five...)) || !slices.Equal(s.Clock, tc.clock) ||
			!slices.Equal(s.Probe, tc.clock) {
			t.Errorf("%s: %+v, want Clock and Probe %q", tc.name, s, tc.clock)
		}
	}
	noWorkerA := lab.G0b()
	noWorkerA.VMs = slices.DeleteFunc(noWorkerA.VMs, func(v lab.VM) bool { return v.Name == "worker-a" })
	if s, err := MachineSets(noWorkerA, topology.G0b(), m01, t4); err == nil {
		t.Errorf("T4 on a lab without worker-a: MachineSets = %+v", s)
	}
	if _, err := MachineSets(lab.G0b(), topology.G0b(), g0a.Call{Caller: "ua-a", Callee: "injector", Duration: 20 * time.Second}, nil); err == nil {
		t.Error("MachineSets took the injector, a lab host but no UA, as a UA")
	}
	// On the G2 path Kamailio picks the relay a stop hits during the call,
	// so the run probes every relay's worker.
	g2 := topology.G0b()
	g2.G2 = true
	for _, tc := range []struct {
		it           *Item
		clock, probe []string
	}{
		{nil, []string{"ua-1", "ua-2"}, []string{"ua-1", "ua-2"}},
		{t4, []string{"ua-1", "ua-2", "worker-a"}, []string{"ua-1", "ua-2", "worker-a", "worker-b"}},
		{&Item{Item: baseline.Item{CaseID: "T5", Variant: "stop-relay"}}, []string{"ua-1", "ua-2", "worker-a"}, []string{"ua-1", "ua-2", "worker-a", "worker-b"}},
		// On the G2 path pidwatch starts at a stop; no-stop has none.
		{&Item{Item: baseline.Item{CaseID: "T3", Variant: "no-stop"}}, []string{"ua-1", "ua-2", "worker-a"}, []string{"ua-1", "ua-2", "worker-a"}},
	} {
		s, err := MachineSets(lab.G0b(), g2, m01, tc.it)
		if err != nil || !slices.Equal(s.Clock, tc.clock) || !slices.Equal(s.Probe, tc.probe) {
			t.Errorf("G2 %+v: Clock %q, Probe %q, %v; want %q, %q", tc.it, s.Clock, s.Probe, err, tc.clock, tc.probe)
		}
	}
	// A relay that no lab VM runs has no VM to capture.
	g2.Relays = append(g2.Relays, topology.Relay{Host: topology.Host{Name: "relay-9"}})
	if vms, err := relayVMs(lab.G0b(), g2); err == nil || !strings.Contains(err.Error(), "relay-9") {
		t.Errorf("relayVMs with relay-9: %q, %v; want an error naming it", vms, err)
	}
	if s, err := MachineSets(lab.G0b(), g2, m01, t4); err == nil || !strings.Contains(err.Error(), "relay-9") {
		t.Errorf("T4 on G2 with relay-9: %+v, %v; want an error naming it", s, err)
	}
	if s, err := MachineSets(lab.G0b(), topology.G0b(), m01, &Item{Item: baseline.Item{CaseID: "T1", Variant: "soon"}}); err == nil {
		t.Errorf("T1 soon, no delay: MachineSets = %+v", s)
	}
	s, _ := MachineSets(lab.G0b(), topology.G0b(), m01, nil)
	s.Boot[0], s.Steal[0] = "x", "x"
	if again, _ := MachineSets(lab.G0b(), topology.G0b(), m01, nil); again.Boot[0] != "cp" || again.Steal[0] != "lab-host" {
		t.Error("the sets share storage between calls")
	}
}
