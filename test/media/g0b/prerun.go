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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// GateResult is what PreRun found. NotStarted holds the reasons, Ran the
// gates taken; convergence times are by VM of Sets.Probe and from the
// first wait to the last.
type GateResult struct {
	NotStarted             []string
	Host                   HostFacts
	VMs                    map[string]VMFacts
	RevertedAt             *time.Time
	RunsSinceRevert        int
	Ran                    []string
	ConvergenceSeconds     map[string]float64
	ConvergenceWallSeconds float64
}

// PreRun takes the gates after the monitors are ready: the host's, the
// drift ones and, for each lab VM, its boot files, clocksource and kernel
// against the build. Only when all of them hold does it wait, up to 15
// minutes, for chrony in each VM it probes to converge. Every reading goes
// to lab/before. An error is a run that could not record its gates.
func PreRun(ctx context.Context, d Deps, rc RunContext) (GateResult, error) {
	var g GateResult
	var why []string
	g.Host, g.Ran, why = hostGates(ctx, d)
	ran, w, err := driftGates(ctx, d, rc, &g.Host, "before")
	if err != nil {
		// The gates already failed stay failed.
		g.NotStarted = why
		return g, err
	}
	g.Ran, why = append(g.Ran, ran...), append(why, w...)
	g.VMs, ran, w = vmGates(ctx, d, rc)
	g.Ran, why = append(g.Ran, ran...), append(why, w...)
	if g.RevertedAt, g.RunsSinceRevert, err = recordRevert(d, rc); err != nil {
		g.NotStarted = why
		return g, err
	}
	if len(why) == 0 {
		g.Ran = append(g.Ran, lab.ConvergenceGate)
		why = converge(ctx, d, rc, &g)
	}
	g.NotStarted = why
	before := filepath.Join(rc.Dir, "lab", "before")
	mem, err := fs.ReadFile(hostRoot, "proc/meminfo")
	if err == nil {
		err = os.WriteFile(filepath.Join(before, "meminfo.txt"), mem, 0o600)
	}
	// The lab's own table; the host's others stay out of the evidence.
	if table, terr := d.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab"); err == nil && terr == nil {
		err = os.WriteFile(filepath.Join(before, "nft-ruleset.txt"), table, 0o600)
	}
	for name, v := range map[string]any{"host.json": g.Host, "vms.json": g.VMs, "kernel.json": kernelStates(g.Host, g.VMs)} {
		if err == nil {
			err = lab.WriteRecord(filepath.Join(before, name), v)
		}
	}
	return g, err
}

// converge waits for chrony in each VM of rc.Sets.Probe at once, by the
// host's monotonic clock, and puts each VM's wait in g.
func converge(ctx context.Context, d Deps, rc RunContext, g *GateResult) []string {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var why []string
	g.ConvergenceSeconds = map[string]float64{}
	env := d.env()
	start := d.Mono()
	for _, name := range rc.Sets.Probe {
		wg.Go(func() {
			from := d.Mono()
			v, verr := d.Lab.VM(name)
			read := func(ctx context.Context) (clock.Tracking, error) {
				if verr != nil {
					return clock.Tracking{}, verr
				}
				return labctl.ReadTracking(ctx, env, v)
			}
			p := clock.DefaultConvergeParams()
			c, err := clock.WaitConverged(ctx, read, p, d.Now, d.Sleep)
			secs := (d.Mono() - from).Seconds()
			mu.Lock()
			defer mu.Unlock()
			f := g.VMs[name]
			f.Convergence = c
			g.VMs[name], g.ConvergenceSeconds[name] = f, secs
			switch {
			case err != nil:
				why = append(why, reason(lab.ConvergenceGate, "%s: %v", name, err))
			case !c.Converged:
				why = append(why, reason(lab.ConvergenceGate, "%s: not converged in %v; last tracking %q", name, p.MaxWait, c.Last.Line))
			}
		})
	}
	wg.Wait()
	g.ConvergenceWallSeconds = (d.Mono() - start).Seconds()
	slices.Sort(why)
	return why
}
