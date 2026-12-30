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

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Sets are the three lists of machines the records of a run cover; none
// stands in for another. Boot is the lab VMs, whose boot baselines every
// run reads. Steal is the lab host, by its role, and each VM, whose steal
// time every run samples. Clock is the VMs whose clocks the run converts
// readings from: those of the caller and the callee, then any extra, then
// once the run has its readings each VM of Probe with one. Probe is the
// VMs the run probes and watches chrony on: Clock, and on the G2 path the
// workers of the relays a stop may hit.
type Sets struct {
	Boot, Steal, Clock, Probe []string
}

// RunContext is where one run keeps its evidence. Each step that reads or
// writes evidence gets it, so none reads another run's.
type RunContext struct {
	RunID, Dir string
	Sets       Sets
	// Item is the baseline item the run runs; nil for the smoke M01.
	Item *Item
	// Reverted, if set, is the file in which the case's driver keeps
	// labctl's record of the worker it reverts while the call goes on.
	Reverted string
	// The older chart's g2.cfg, when a helm step takes Kamailio from it to
	// this build's, or back to it, while the call goes on.
	G2CfgFrom string
	G2CfgTo   string
}

// g2CfgChanges reports whether a helm step crosses the run's call.
func (rc RunContext) g2CfgChanges() bool { return rc.G2CfgFrom != "" || rc.G2CfgTo != "" }

// MachineSets returns the Sets of a run of item it, nil for the smoke M01,
// with call c on l.
func MachineSets(l lab.Lab, t topology.Topology, c g0a.Call, it *Item) (Sets, error) {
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
	// On the G2 path the stop's reading picks the worker (settled).
	var extra []string
	if !t.G2 {
		extra = it.ExtraClock()
	}
	for _, vm := range extra {
		if _, err := l.VM(vm); err != nil {
			return Sets{}, err
		}
		s.Clock = append(s.Clock, vm)
	}
	s.Probe = slices.Clone(s.Clock)
	su, err := setupOf(it, t, c)
	if err != nil {
		return Sets{}, err
	}
	if !t.G2 || !su.stops() {
		return s, nil
	}
	// Kamailio picks the relay to stop during the call.
	vms, err := relayVMs(l, t)
	if err != nil {
		return Sets{}, err
	}
	for _, vm := range vms {
		if !slices.Contains(s.Probe, vm) {
			s.Probe = append(s.Probe, vm)
		}
	}
	return s, nil
}

// settled is Clock and each VM of Probe outside it with one of readings,
// in Probe's order.
func (s Sets) settled(readings []Reading) []string {
	clock := slices.Clone(s.Clock)
	for _, vm := range s.Probe {
		if !slices.Contains(clock, vm) && slices.ContainsFunc(readings, func(r Reading) bool { return r.VM == vm }) {
			clock = append(clock, vm)
		}
	}
	return clock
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
