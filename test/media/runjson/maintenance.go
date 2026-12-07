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

package runjson

import "slices"

// maintenanceSources are the sources of maintenance windows.
var maintenanceSources = []string{"provider-notice", "boot-id-change", "clock-step", "steal-time", "kernel-clock-message"}

// sourceRecords are the kinds of record each source of maintenance windows
// is worked out from. No notice from a cloud provider can be had for this
// lab host yet, so provider-notice does not occur now.
var sourceRecords = map[MaintenanceSource][]FileKind{
	"provider-notice":      {"maintenance-events"},
	"boot-id-change":       {"kernel-state"},
	"clock-step":           {"clock-probes", "chronyd-log"},
	"steal-time":           {"steal-time"},
	"kernel-clock-message": {"kernel-log"},
}

// maintenance checks the maintenance windows and the steal time samples
// of a lab run.
func (c *checker) maintenance(r *Run) {
	l := r.Lab
	if l == nil {
		return
	}
	ids := map[ID]bool{}
	for i, m := range l.Maintenance {
		p := index("lab.maintenance", i)
		if dup(ids, m.ID) {
			c.add(join(p, "id"), "%s is listed twice", m.ID)
		}
		if kinds := sourceRecords[m.Source]; kinds != nil {
			c.fileRef(r, join(p, "record"), m.Record, kinds...)
		}
		switch {
		case m.To.Before(m.From):
			c.add(join(p, "to"), "is before from")
		case m.To.Before(r.Start) || m.From.After(r.End):
			c.add(p, "lies outside the run")
		}
		if m.Detail == "" {
			c.add(join(p, "detail"), "is required")
		}
	}
	if !(l.StealThreshold > 0 && l.StealThreshold <= 1) {
		c.add("lab.stealThreshold", "is %v, want more than 0 to 1", l.StealThreshold)
	}
	var hosts []Name
	for i, s := range l.StealTime {
		hosts = append(hosts, s.Host)
		c.fileRef(r, join(index("lab.stealTime", i), "file"), s.File, "steal-time")
	}
	// The samples start with the monitors, which a gate may stop first.
	if len(l.StealTime) > 0 || len(r.NotStarted) == 0 {
		c.machines("lab.stealTime", hosts)
	}
}

// machines reports hosts unless they are exactly labMachines.
func (c *checker) machines(path string, hosts []Name) {
	if !slices.Equal(slices.Sorted(slices.Values(hosts)), labMachines) {
		c.add(path, "are for %v, want lab-host and the five lab VMs, %v", hosts, labMachines)
	}
}
