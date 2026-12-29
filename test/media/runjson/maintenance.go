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

import (
	"slices"
	"time"
)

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
	if v := l.Reverted; v != nil {
		c.reverted(r, v)
		if !slices.Contains(hosts, v.VM) {
			hosts = append(hosts, v.VM)
		}
	}
	// The samples start with the monitors, which a gate may stop first.
	if len(l.StealTime) > 0 || len(r.NotStarted) == 0 {
		c.machines(r, "lab.stealTime", hosts)
	}
}

// reverted checks v, the VM that the case reverted during r.
func (c *checker) reverted(r *Run, v *Reverted) {
	if r.Purpose != "smoke" {
		c.add("lab.reverted", "is only for a smoke run")
	}
	if !slices.Contains(r.vms(), v.VM) {
		c.add("lab.reverted.vm", "is %s, want one of %v", v.VM, r.vms())
	}
	if v.At.Before(r.Start) || v.At.After(r.End) {
		c.add("lab.reverted.at", "lies outside the run")
	}
	c.fileRef(r, "lab.reverted.record", v.Record, "lab-record")
}

// machines reports hosts unless they are exactly the lab host and r's lab
// VMs.
func (c *checker) machines(r *Run, path string, hosts []Name) {
	if want := slices.Sorted(slices.Values(append(r.vms(), "lab-host"))); !slices.Equal(slices.Sorted(slices.Values(hosts)), want) {
		c.add(path, "are for %v, want lab-host and the five lab VMs, %v", hosts, want)
	}
}

// monitored are the sources each lab run watches.
var monitored = []MaintenanceSource{"boot-id-change", "clock-step", "steal-time", "kernel-clock-message"}

// journalSources are the sources read from a journal.
var journalSources = []MaintenanceSource{"clock-step", "kernel-clock-message"}

// monitors checks the monitors of the sources of maintenance windows and
// the period they must cover. Without one, "no window" and "not watched"
// look the same, so each source is required. A monitor that did not cover the
// period leaves the file valid; it voids the judgments maintenance could
// cause.
func (c *checker) monitors(r *Run) {
	l := r.Lab
	if l == nil {
		return
	}
	seen := map[MaintenanceSource]bool{}
	for i, m := range l.Monitors {
		p := index("lab.monitors", i)
		if dup(seen, m.Source) {
			c.add(join(p, "source"), "%s is listed twice", m.Source)
		}
		c.fileRef(r, join(p, "file"), m.File, "maintenance-monitor")
		if m.ReadyAt == nil && m.EndReason != "failed-to-start" {
			c.add(join(p, "readyAt"), "is required unless the monitor failed-to-start")
		}
		if m.EndReason == "stopped" && m.To.Before(r.End) {
			c.add(join(p, "to"), "is before the end of the run, but the monitor was stopped")
		}
		switch isJournal := slices.Contains(journalSources, m.Source); {
		case len(m.Journals) == 0 && isJournal:
			c.add(join(p, "journals"), "is required for %s", m.Source)
		case len(m.Journals) > 0 && !isJournal:
			c.add(join(p, "journals"), "is only for %v", journalSources)
		}
		hosts := map[Name]bool{}
		for k, j := range m.Journals {
			jp := index(join(p, "journals"), k)
			if dup(hosts, j.Host) {
				c.add(join(jp, "host"), "%s is listed twice", j.Host)
			}
			for _, f := range []struct{ name, v string }{{"cursorFrom", j.CursorFrom}, {"cursorTo", j.CursorTo}, {"bootID", j.BootID}} {
				if f.v == "" {
					c.add(join(jp, f.name), "is required")
				}
			}
		}
	}
	// A gate may stop the run before the monitors start.
	if len(l.Monitors) > 0 || len(r.NotStarted) == 0 {
		for _, s := range monitored {
			if !seen[s] {
				c.add("lab.monitors", "lacks %s", s)
			}
		}
	}
	var probes []Probes
	if r.Clocks != nil {
		probes = r.Clocks.Probes
	}
	switch first, last := span(probes); {
	case len(probes) == 0 && l.Measure != nil:
		c.add("lab.measure", "is set, but there are no probes")
	case len(probes) > 0 && l.Measure == nil:
		c.add("lab.measure", "is required with probes")
	case l.Measure != nil && (!l.Measure.From.Equal(first) || !l.Measure.To.Equal(last)):
		c.add("lab.measure", "is %s to %s, want the probes, %s to %s", l.Measure.From.Format(time.RFC3339Nano),
			l.Measure.To.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
	}
}

// span returns the first and the last probe time of the probes.
func span(probes []Probes) (first, last time.Time) {
	for i, p := range probes {
		if i == 0 || p.FirstAt.Before(first) {
			first = p.FirstAt
		}
		if p.LastAt.After(last) {
			last = p.LastAt
		}
	}
	return first, last
}

// SetWindows sets the maintenance windows of each judgment of r.
func SetWindows(r *Run) {
	for i, j := range r.Judgments {
		r.Judgments[i].MaintenanceWindows = windows(r, j)
	}
}

// windows returns the IDs of r's maintenance windows that overlap the
// span of j's evidence, both ends included. A judgment without a span
// overlaps none.
func windows(r *Run, j Judgment) []ID {
	if r.Lab == nil || j.EvidenceFrom == nil || j.EvidenceTo == nil {
		return nil
	}
	var ids []ID
	for _, m := range r.Lab.Maintenance {
		if !m.From.After(*j.EvidenceTo) && !m.To.Before(*j.EvidenceFrom) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// judgmentWindows recomputes the maintenance windows of each judgment.
func (c *checker) judgmentWindows(r *Run) {
	for i, j := range r.Judgments {
		want := windows(r, j)
		got := slices.Sorted(slices.Values(j.MaintenanceWindows))
		slices.Sort(want)
		if !slices.Equal(got, want) {
			c.add(join(index("judgments", i), "maintenanceWindows"), "is %v, recomputed %v", j.MaintenanceWindows, want)
		}
	}
}

// covers reports whether m watched all of w: it was ready by the start
// and stopped normally after the end, or for a journal source, the cursors
// of each machine's journal were read before the start and after the end.
func covers(m Monitor, w Interval, machines []Name) bool {
	if slices.Contains(journalSources, m.Source) {
		return !slices.ContainsFunc(machines, func(h Name) bool {
			return !slices.ContainsFunc(m.Journals, func(j Journal) bool {
				return j.Host == h && !j.CursorFromAt.After(w.From) && !j.CursorToAt.Before(w.To)
			})
		})
	}
	return m.EndReason == "stopped" && m.ReadyAt != nil && !m.ReadyAt.After(w.From) && !m.To.Before(w.To)
}

// monitorVoid checks that, when a monitor did not cover the measured
// period, each judgment that maintenance could cause is void with
// observation-requirement/monitor-coverage: a window may have gone
// unseen.
func (c *checker) monitorVoid(r *Run) {
	l := r.Lab
	if l == nil || l.Measure == nil {
		return
	}
	machines := append(r.vms(), "lab-host")
	if !slices.ContainsFunc(l.Monitors, func(m Monitor) bool { return !covers(m, *l.Measure, machines) }) {
		return
	}
	const key = "observation-requirement/monitor-coverage"
	for i, j := range r.Judgments {
		p := index("judgments", i)
		switch {
		case !j.MaintenanceSensitive:
		case j.Result != "void":
			c.add(join(p, "result"), "is %s, but a monitor did not cover the run, which needs void with %s", j.Result, key)
		case !setOf(j.Reasons, reasonKey)[key]:
			c.add(join(p, "reasons"), "lack %s, but a monitor did not cover the run", key)
		}
	}
}
