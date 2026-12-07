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
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// stopTimeout bounds stopping every monitor of a run; one not stopped by
// then is lost.
const stopTimeout = 2 * time.Minute

// Monitors are the monitors of a run: steal time on Sets.Steal, domain
// events and chrony on Sets.Clock, and journals on the lab host and
// Sets.Boot.
type Monitors struct {
	d        Deps
	rc       RunContext
	ws       []watch
	events   []*eventWatch
	journals []*journalWatch
	recs     []MonitorRecord
	stopped  bool
}

// StartMonitors starts every monitor and returns once each is ready.
// When one fails to start, those started are stopped and confirmed, and
// the error is observation-requirement/monitor-ready; Stop still gives
// every record.
func StartMonitors(ctx context.Context, d Deps, rc RunContext) (*Monitors, error) {
	m := &Monitors{d: d, rc: rc}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab"), 0o700); err != nil {
		return nil, err
	}
	m.ws = append(m.ws, stealMonitors(d, rc)...)
	for _, vm := range rc.Sets.Clock {
		w := newEventWatch(d, rc, vm)
		m.events, m.ws = append(m.events, w), append(m.ws, w)
	}
	m.ws = append(m.ws, chronyMonitors(d, rc)...)
	for _, h := range append([]string{lab.HostRole}, rc.Sets.Boot...) {
		w := newJournalWatch(d, rc, h)
		m.journals, m.ws = append(m.journals, w), append(m.ws, w)
	}
	for i, w := range m.ws {
		if err := w.start(ctx); err != nil {
			m.ws = m.ws[:i+1]
			_, serr := m.Stop(ctx)
			return m, errors.Join(errors.New(reason("monitor-ready", "%v", err)), serr)
		}
	}
	return m, nil
}

// Stop stops each monitor, collects the VMs' files and writes
// lab/monitors.json and lab/domain-events.txt, the clock VMs' records in
// order. It is done once; later calls return the same records.
func (m *Monitors) Stop(ctx context.Context) ([]MonitorRecord, error) {
	if m.stopped {
		return m.recs, nil
	}
	m.stopped = true
	deadline := time.Now().Add(stopTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	ctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	byVM := map[string][]int{}
	for _, w := range m.ws {
		recs := w.stop(ctx)
		if u, ok := w.(*vmUnit); ok {
			for i := range recs {
				byVM[u.vm] = append(byVM[u.vm], len(m.recs)+i)
			}
		}
		m.recs = append(m.recs, recs...)
	}
	for _, vm := range m.d.Lab.Names() {
		var sub []MonitorRecord
		for _, i := range byVM[vm] {
			sub = append(sub, m.recs[i])
		}
		if len(sub) > 0 {
			for j, r := range collect(ctx, m.d, m.rc, vm, sub) {
				m.recs[byVM[vm][j]] = r
			}
		}
	}
	err := lab.WriteRecord(filepath.Join(m.rc.Dir, "lab", "monitors.json"), m.recs)
	var all []byte
	for _, w := range m.events {
		b, rerr := os.ReadFile(w.file)
		all, err = append(all, b...), errors.Join(err, rerr)
	}
	return m.recs, errors.Join(err, os.WriteFile(filepath.Join(m.rc.Dir, "lab", "domain-events.txt"), all, 0o600))
}

// ClockEvents counts each clock VM's events that void its clock.
func (m *Monitors) ClockEvents() map[string]int {
	n := map[string]int{}
	for _, w := range m.events {
		n[w.rec.Host] = w.clockEvents()
	}
	return n
}

// BootChanged lists the machines whose journals show a second boot.
func (m *Monitors) BootChanged() []string {
	var out []string
	for _, w := range m.journals {
		if w.bootChanged() {
			out = append(out, w.machine)
		}
	}
	return out
}

// Chronyd returns chronyd's messages on machine during the run.
func (m *Monitors) Chronyd(machine string) []string {
	for _, w := range m.journals {
		if w.machine == machine {
			return w.chronyd
		}
	}
	return nil
}
