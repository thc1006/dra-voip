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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// HostNS is ns of the lab host's CLOCK_REALTIME: a probe's t1 and t4, and
// the run's main timeline.
type HostNS int64

// VMNS is ns of one VM's CLOCK_REALTIME: its probes' t2 and t3 and its
// readings. Two VMs' are not comparable.
type VMNS int64

// Reading is one reading on VM's clock that a run maps to the main
// timeline: Source is w0, wavpoll, recorder-disconnect, anchor, or the
// observer of an injection.
type Reading struct {
	VM, Source string
	At         VMNS
}

// probeBinary is probe next to g0run, where lab.sh push puts it; tests
// replace it.
var probeBinary = func() (string, error) { return lab.Tool("probe") }

// The probe schedule: one probe every 2 ms to resp on port 9500.
const (
	probePort  = "9500"
	probeEvery = "2000"
	probePoll  = 100 * time.Millisecond
)

// Probes are the clock probes of a run, one to each VM it probes; clock
// is the run's clock VMs.
type Probes struct {
	d     Deps
	vms   []string
	clock []string
	files []string
	procs []lab.Proc
}

// probeFile is the record of the probe to vm.
func probeFile(rc RunContext, vm string) string {
	return filepath.Join(rc.Dir, "clock", "probe-"+vm+".txt")
}

// StartProbes starts probe from the host to resp on each VM of
// rc.Sets.Probe, writing clock/probe-<vm>.txt and .stderr. When one fails
// to start, those started are interrupted and waited for.
func StartProbes(ctx context.Context, d Deps, rc RunContext) (*Probes, error) {
	bin, err := probeBinary()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "clock"), 0o700); err != nil {
		return nil, err
	}
	p := &Probes{d: d, clock: rc.Sets.Clock}
	for _, name := range rc.Sets.Probe {
		v, err := d.Lab.VM(name)
		var proc lab.Proc
		if err == nil {
			proc, err = p.start(ctx, bin, v, probeFile(rc, name))
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("probe to %s: %w", name, err), p.halt())
		}
		p.vms, p.files, p.procs = append(p.vms, name), append(p.files, probeFile(rc, name)), append(p.procs, proc)
	}
	return p, nil
}

func (p *Probes) start(ctx context.Context, bin string, v lab.VM, file string) (lab.Proc, error) {
	stderr, err := os.Create(file[:len(file)-len(".txt")] + ".stderr")
	if err != nil {
		return nil, err
	}
	proc, err := p.d.Start(ctx, []string{bin, v.Mgmt.String(), probePort, probeEvery, file}, io.Discard, stderr)
	if err != nil {
		_ = stderr.Close()
		return nil, err
	}
	return &closing{proc, stderr}, nil
}

// closing closes the stderr file of a proc once it is waited for.
type closing struct {
	lab.Proc
	f *os.File
}

func (c *closing) Wait() (int, error) {
	code, err := c.Proc.Wait()
	return code, errors.Join(err, c.f.Close())
}

// halt interrupts every probe and waits for it.
func (p *Probes) halt() error {
	var errs []error
	for i, proc := range p.procs {
		if err := proc.Interrupt(); err != nil {
			errs = append(errs, fmt.Errorf("probe to %s: %w", p.vms[i], err))
		}
		if _, err := proc.Wait(); err != nil {
			errs = append(errs, fmt.Errorf("probe to %s: %w", p.vms[i], err))
		}
	}
	p.procs = nil
	return errors.Join(errs...)
}

// readRecord parses the whole lines of a running probe's record; a part
// line at its end is not yet written. An empty record has no probes.
func readRecord(path string) (clock.Record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return clock.Record{}, err
	}
	b = b[:bytes.LastIndexByte(b, '\n')+1]
	if len(b) == 0 {
		return clock.Record{}, nil
	}
	return clock.ParseProbes(bytes.NewReader(b))
}

// TailCoverage is how far one clock VM's probes reach past its last
// reading, both on its own clock.
type TailCoverage struct {
	LastReading, LastProbeT2 VMNS
	MarginMs                 float64
	Covered                  bool
}

// tailMargin is how far the probes must reach past a VM's last reading.
const tailMargin = 100 * time.Millisecond

// Stop interrupts the probes once each clock VM's record has an answered
// probe 100 ms past its latest reading of any source, by its own clock,
// waiting up to 2 s for each by the host's monotonic clock. A VM whose
// probes stop short is not covered; a clock VM without a reading is an
// error. The probes stop in any case.
func (p *Probes) Stop(ctx context.Context, readings []Reading) (map[string]TailCoverage, error) {
	last := map[string]VMNS{}
	for _, r := range readings {
		if v, ok := last[r.VM]; !ok || r.At > v {
			last[r.VM] = r.At
		}
	}
	var errs []error
	for i, vm := range p.vms {
		at, ok := last[vm]
		if !ok {
			if slices.Contains(p.clock, vm) {
				errs = append(errs, fmt.Errorf("no reading of %s to cover", vm))
			}
			continue
		}
		deadline := p.d.Mono() + tailWait
		for {
			rec, err := readRecord(p.files[i])
			if err != nil || lastT2At(rec.Probes) >= int64(at)+int64(tailMargin) || p.d.Mono() >= deadline {
				break
			}
			if err := p.d.Sleep(ctx, probePoll); err != nil {
				break
			}
		}
	}
	errs = append(errs, p.halt())
	cov := map[string]TailCoverage{}
	for i, vm := range p.vms {
		rec, err := readRecord(p.files[i])
		if err != nil {
			errs = append(errs, fmt.Errorf("probe record of %s: %w", vm, err))
			continue
		}
		if rec.Final == nil {
			errs = append(errs, fmt.Errorf("probe record of %s has no final line", vm))
		}
		if at, ok := last[vm]; ok {
			c := TailCoverage{LastReading: at}
			if t2 := lastT2At(rec.Probes); t2 != math.MinInt64 {
				c.LastProbeT2, c.MarginMs = VMNS(t2), float64(VMNS(t2)-at)/1e6
				c.Covered = VMNS(t2)-at >= VMNS(tailMargin)
			}
			cov[vm] = c
		}
	}
	return cov, errors.Join(errs...)
}
