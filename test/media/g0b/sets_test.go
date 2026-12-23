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

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestMachineSets(t *testing.T) {
	five := []string{"cp", "worker-a", "worker-b", "ua-1", "ua-2"}
	for _, tc := range []struct {
		name  string
		call  g0a.Call
		extra []string
		clock []string
	}{
		{"M01", m01, nil, []string{"ua-1", "ua-2"}},
		{"stopped relay", m01, []string{"worker-a"}, []string{"ua-1", "ua-2", "worker-a"}},
		{"both UAs on ua-1", g0a.Call{Caller: "ua-a", Callee: "ua-c", Duration: 20 * time.Second}, nil, []string{"ua-1"}},
		{"callee first", g0a.Call{Caller: "ua-b", Callee: "ua-a", Duration: 20 * time.Second}, nil, []string{"ua-2", "ua-1"}},
	} {
		s, err := MachineSets(lab.G0b(), topology.G0b(), tc.call, tc.extra...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(s.Boot, five) || !slices.Equal(s.Steal, append([]string{"lab-host"}, five...)) || !slices.Equal(s.Clock, tc.clock) {
			t.Errorf("%s: %+v, want Clock %q", tc.name, s, tc.clock)
		}
	}
	for name, extra := range map[string][]string{"not a VM": {"worker-c"}, "twice": {"ua-1"}, "the host": {"lab-host"}} {
		if s, err := MachineSets(lab.G0b(), topology.G0b(), m01, extra...); err == nil {
			t.Errorf("%s: MachineSets = %+v", name, s)
		}
	}
	if _, err := MachineSets(lab.G0b(), topology.G0b(), g0a.Call{Caller: "ua-a", Callee: "injector", Duration: 20 * time.Second}); err == nil {
		t.Error("MachineSets took the injector, a lab host but no UA, as a UA")
	}
	// On the G2 path, too, a relay's worker is a clock VM only as an extra:
	// no reading of the run is on its clock.
	g2 := topology.G0b()
	g2.G2 = true
	for _, extra := range [][]string{nil, {"worker-a"}} {
		s, err := MachineSets(lab.G0b(), g2, m01, extra...)
		if want := append([]string{"ua-1", "ua-2"}, extra...); err != nil || !slices.Equal(s.Clock, want) {
			t.Errorf("G2 with extra %q: Clock %q, %v; want %q", extra, s.Clock, err, want)
		}
	}
	// A relay that no lab VM runs has no VM to capture.
	g2.Relays = append(g2.Relays, topology.Relay{Host: topology.Host{Name: "relay-9"}})
	if vms, err := relayVMs(lab.G0b(), g2); err == nil || !strings.Contains(err.Error(), "relay-9") {
		t.Errorf("relayVMs with relay-9: %q, %v; want an error naming it", vms, err)
	}
	s, _ := MachineSets(lab.G0b(), topology.G0b(), m01)
	s.Boot[0], s.Steal[0] = "x", "x"
	if again, _ := MachineSets(lab.G0b(), topology.G0b(), m01); again.Boot[0] != "cp" || again.Steal[0] != "lab-host" {
		t.Error("the sets share storage between calls")
	}
}
