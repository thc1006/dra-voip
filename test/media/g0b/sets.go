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
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Sets are the three lists of machines the records of a run cover; none
// stands in for another. Boot is the lab VMs, whose boot baselines every
// run reads. Steal is the lab host, by its role, and each VM, whose steal
// time every run samples. Clock is the VMs whose clocks the run converts
// readings from: those of the caller and the callee, then any extra, then
// on the G2 path the relays' and Kamailio's.
type Sets struct {
	Boot, Steal, Clock []string
}

// RunContext is where one run keeps its evidence. Each step that reads or
// writes evidence gets it, so none reads another run's.
type RunContext struct {
	RunID, Dir string
	Sets       Sets
	// Item is the baseline item the run runs; nil for the smoke M01.
	Item *Item
}

// MachineSets returns the Sets of call c on l. extraClock adds VMs whose
// clocks a variant reads too, such as a relay's worker.
func MachineSets(l lab.Lab, t topology.Topology, c g0a.Call, extraClock ...string) (Sets, error) {
	s := Sets{Boot: l.Names(), Steal: l.StealHosts()}
	for _, ua := range []string{c.Caller, c.Callee} {
		if _, err := t.UA(ua); err != nil {
			return Sets{}, err
		}
		vm, err := l.HostOf(ua)
		if err != nil {
			return Sets{}, err
		}
		if !slices.Contains(s.Clock, vm.Name) {
			s.Clock = append(s.Clock, vm.Name)
		}
	}
	for _, vm := range extraClock {
		if _, err := l.VM(vm); err != nil {
			return Sets{}, err
		}
		if slices.Contains(s.Clock, vm) {
			return Sets{}, fmt.Errorf("%s is in the clock set already", vm)
		}
		s.Clock = append(s.Clock, vm)
	}
	if !t.G2 {
		return s, nil
	}
	// The relays' logs and journals are dated by their workers' clocks,
	// Kamailio's and the executor's logs by cp's.
	vms, err := relayVMs(l, t)
	if err != nil {
		return Sets{}, err
	}
	kam, err := l.HostOf("kamailio")
	if err != nil {
		return Sets{}, err
	}
	for _, vm := range append(vms, kam.Name) {
		if !slices.Contains(s.Clock, vm) {
			s.Clock = append(s.Clock, vm)
		}
	}
	return s, nil
}

// relayVMs are the VMs of t's relays, each once.
func relayVMs(l lab.Lab, t topology.Topology) ([]string, error) {
	var vms []string
	for _, r := range t.Relays {
		vm, err := l.HostOf(r.Name)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(vms, vm.Name) {
			vms = append(vms, vm.Name)
		}
	}
	return vms, nil
}
