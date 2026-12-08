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
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// VMFacts are the readings of one lab VM a run's gates take.
type VMFacts struct {
	Kernel      lab.KernelState
	Boot        lab.BootRecord
	Clocksource string
	Convergence clock.Convergence
}

// vmGates reads each VM of rc.Sets.Boot as the build checks do and
// compares its boot files, command line and kernel with the build's.
func vmGates(ctx context.Context, d Deps, rc RunContext) (map[string]VMFacts, []string, []string) {
	facts := map[string]VMFacts{}
	var why []string
	for _, name := range rc.Sets.Boot {
		v, err := d.Lab.VM(name)
		i := slices.IndexFunc(d.Build.VMs, func(r lab.VMRecord) bool { return r.Name == name })
		if err == nil && i < 0 {
			err = fmt.Errorf("the build record has no %s", name)
		}
		if err != nil {
			why = append(why, reason("boot-files", "%v", err))
			continue
		}
		base := d.Build.VMs[i].Boot
		var f VMFacts
		r, err := labctl.VMFacts(ctx, d.env(), v)
		f.Boot, f.Clocksource = r.Boot, r.Clocksource
		if err != nil {
			why = append(why, reason("boot-files", "%s: %v", name, err))
		} else {
			for _, diff := range lab.CheckBoot(base, r.Boot) {
				why = append(why, reason("boot-files", "%s: %s", name, diff))
			}
			if r.Clocksource != "kvm-clock" {
				why = append(why, reason("clocksource", "%s: %q, want kvm-clock", name, r.Clocksource))
			}
		}
		if f.Kernel, err = lab.ReadKernelState(d.SSH.FS(ctx, d.Exec, v.Mgmt)); err != nil {
			why = append(why, reason("kernel-release", "%s: %v", name, err))
		} else {
			why = append(why, labeled(name, lab.CheckKernel(f.Kernel, 0, base.Release))...)
		}
		facts[name] = f
	}
	return facts, []string{"boot-files", "clocksource", "kernel-taint", "kernel-release"}, why
}
