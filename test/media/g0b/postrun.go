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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// StealThreshold is the steal fraction of a second on the lab host that
// makes it a maintenance window.
const StealThreshold = 0.10

// After is the lab as a run left it. Changed names what differs from
// before the run or fails a gate now; TaintAdded the taint bits set on
// any machine since; BootIDChanged the machines that booted again;
// StealWindows the lab host's seconds of steal over StealThreshold. Void
// is for reasons the clock judgments are void, which Judge adds.
type After struct {
	Host          HostFacts
	VMs           map[string]VMFacts
	Changed       []string
	TaintAdded    uint64
	BootIDChanged []string
	StealWindows  []lab.Window
	Void          []string
}

// PostRun reads the lab again when a run ends and compares it with what
// the run's own lab/before holds: the bridge netfilter state, the host
// gates and the drift ones taken again, each machine's kernel taint and
// boot ID. A run whose lab/before is missing is an error, so another
// run's directory is never compared with. It writes lab/after.
func PostRun(ctx context.Context, d Deps, rc RunContext, before GateResult) (After, error) {
	var a After
	var b HostFacts
	raw, err := os.ReadFile(filepath.Join(rc.Dir, "lab", "before", "host.json"))
	if err == nil {
		err = json.Unmarshal(raw, &b)
	}
	if err != nil {
		return a, fmt.Errorf("no lab/before of run %s: %w", rc.RunID, err)
	}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab", "after"), 0o700); err != nil {
		return a, err
	}
	var why []string
	a.Host, _, why = hostGates(ctx, d)
	_, w, err := driftGates(ctx, d, rc, &a.Host, "after")
	if err != nil {
		return a, err
	}
	for _, f := range bridgenf.Changed(b.Bridge, a.Host.Bridge) {
		a.Changed = append(a.Changed, "environment-assumption/bridge-netfilter: "+f+" changed")
	}
	a.Changed = append(a.Changed, append(why, w...)...)
	if a.Host.LibvirtRulesSHA256 != b.LibvirtRulesSHA256 {
		a.Changed = append(a.Changed, "environment-assumption/libvirt-rules: the lab's rules changed during the run")
	}
	a.TaintAdded = lab.TaintAdded(b.Kernel, a.Host.Kernel)
	if a.Host.Kernel.BootID != b.Kernel.BootID {
		a.BootIDChanged = append(a.BootIDChanged, lab.HostRole)
	}
	a.VMs = map[string]VMFacts{}
	for _, name := range rc.Sets.Boot {
		v, err := d.Lab.VM(name)
		var k lab.KernelState
		if err == nil {
			k, err = lab.ReadKernelState(d.SSH.FS(ctx, d.Exec, v.Mgmt))
		}
		if err != nil {
			a.Changed = append(a.Changed, fmt.Sprintf("observation-requirement/kernel-state: %s cannot be read: %v", name, err))
			continue
		}
		a.VMs[name] = VMFacts{Kernel: k}
		a.TaintAdded |= lab.TaintAdded(before.VMs[name].Kernel, k)
		if k.BootID != before.VMs[name].Kernel.BootID {
			a.BootIDChanged = append(a.BootIDChanged, name)
		}
	}
	if f, err := os.Open(filepath.Join(rc.Dir, "lab", "steal-"+lab.HostRole+".txt")); err == nil {
		s, perr := lab.ParseStealSamples(f)
		_ = f.Close()
		if perr != nil {
			a.Changed = append(a.Changed, "observation-requirement/steal-time: "+perr.Error())
		}
		a.StealWindows = lab.StealWindows(s, StealThreshold)
	}
	for name, v := range map[string]any{"host.json": a.Host, "vms.json": a.VMs, "after.json": a, "kernel.json": kernelStates(a.Host, a.VMs)} {
		if err := lab.WriteRecord(filepath.Join(rc.Dir, "lab", "after", name), v); err != nil {
			return a, err
		}
	}
	return a, nil
}
