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
	"io/fs"
	"math"
	"os"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// The window's last probe must be followed, on the VM's own clock, by a
// probe 50 ms later.
const (
	preRunWait = 15 * time.Second
	tailNear   = 50 * time.Millisecond
	tailWait   = 2 * time.Second
)

// PreRun checks the clock bound of each clock VM over 10 s of probes
// before the run (design 8.1 L868). Each probe of the window is a reading
// at its own t2, bounded by the probes within 50 ms of it on that VM's
// clock. ε_rel over 20 ms is declared-limit/epsilon-rel, as is a window
// whose bounds do not intersect; a window it cannot fill is
// observation-requirement/probe-coverage. An error is a record it could
// not read.
func (p *Probes) PreRun(ctx context.Context) ([]PreRunResult, error) {
	var out []PreRunResult
	for i, vm := range p.vms {
		r, err := p.preRun(ctx, vm, p.files[i])
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (p *Probes) preRun(ctx context.Context, vm, file string) (PreRunResult, error) {
	r := PreRunResult{VM: vm}
	cover := func(format string, a ...any) (PreRunResult, error) {
		r.Reason = reason("probe-coverage", "%s: "+format, append([]any{vm}, a...)...)
		return r, nil
	}
	// wait rereads the record, when it grew, until ok holds or the
	// monotonic deadline passes, every 100 ms.
	var rec clock.Record
	size := int64(-1)
	wait := func(deadline time.Duration, ok func() bool) (bool, error) {
		for {
			fi, err := os.Stat(file)
			if err == nil && fi.Size() != size {
				size = fi.Size()
				rec, err = readRecord(file)
			}
			// The probe may not have created it yet.
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
			if err != nil {
				return false, err
			}
			if ok() {
				return true, nil
			}
			if p.d.Mono() >= deadline {
				return false, nil
			}
			if err := p.d.Sleep(ctx, probePoll); err != nil {
				return false, err
			}
		}
	}
	last := -1
	filled, err := wait(p.d.Mono()+preRunWait, func() bool {
		var ok bool
		r, last, ok = window(rec.Probes)
		return ok
	})
	r.VM = vm
	switch {
	case err != nil:
		return r, err
	case size < 0:
		return cover("the probe never created its record; see clock/probe-%s.stderr", vm)
	case last < 0:
		return cover("no probe after the warm-up of %d follows an answered one", warmupProbes)
	case !filled:
		return cover("the record stopped before %v of probes", preRunSpan)
	}
	ps := rec.Probes
	lastT2 := ps[last].T2
	ok, err := wait(p.d.Mono()+tailWait, func() bool { return lastT2At(rec.Probes) >= lastT2+int64(tailNear) })
	switch {
	case err != nil:
		return r, err
	case !ok:
		return cover("no probe answered %v after the window's last on its clock", tailNear)
	}
	eps, err := clock.PreRun(rec.Probes, int64(r.From), int64(r.To), lab.BuildRateBound)
	r.EpsilonMs = eps / 1e6
	limit := float64(lab.BuildEpsilonMax) / 1e6
	switch {
	case errors.Is(err, clock.ErrEmptyIntersection):
		r.Reason = reason("epsilon-rel", "%s: the probe bounds do not intersect: %v", vm, err)
	case err != nil:
		return cover("%v", err)
	case math.IsNaN(r.EpsilonMs) || r.EpsilonMs > limit:
		r.Reason = reason("epsilon-rel", "%s: %.3f ms before the run, over %g ms", vm, r.EpsilonMs, limit)
	}
	return r, nil
}

// lastT2At is the latest t2 of an answered probe, or MinInt64.
func lastT2At(ps []clock.Probe) int64 {
	t := int64(math.MinInt64)
	for _, q := range ps {
		if !q.Lost {
			t = max(t, q.T2)
		}
	}
	return t
}
