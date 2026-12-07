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

package labctl

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// VMFacts reads what the build record keeps of VM v: its domain, the
// kernel, initrd and command line it boots with their hashes on the host,
// and what the running VM reports of them. Every read is tried, and each
// failure is in the error.
func VMFacts(ctx context.Context, e Env, v lab.VM) (lab.VMRecord, error) {
	r := lab.VMRecord{Name: v.Name, Domain: lab.DomainName(v.Name), MgmtMAC: lab.MgmtMAC(v), MediaMAC: lab.MediaMAC(v),
		MgmtTap: lab.MgmtTap(v.Name), MediaTap: lab.MediaTap(v.Name)}
	var errs []error
	note := func(err error) { errs = append(errs, err) }
	u, err := lab.VMUUID(v.Name)
	r.UUID = u
	note(err)
	r.Boot.VM = v.Name
	if x, err := e.virsh(ctx, "dumpxml", r.Domain); err != nil {
		note(err)
	} else if r.Boot.Boot, err = lab.ParseDomainBoot(x); err != nil {
		note(fmt.Errorf("%s: %w", r.Domain, err))
	} else {
		r.Boot.KernelSHA256, err = e.hostSum(ctx, "kernel", r.Boot.Kernel)
		note(err)
		r.Boot.InitrdSHA256, err = e.hostSum(ctx, "initrd", r.Boot.Initrd)
		note(err)
	}
	if out, err := e.onVM(ctx, v, "uname", "-r"); err != nil {
		note(err)
	} else {
		r.Boot.Release = strings.TrimSuffix(string(out), "\n")
	}
	if out, err := e.onVM(ctx, v, "cat", "/proc/cmdline"); err != nil {
		note(err)
	} else {
		r.Boot.ProcCmdline = strings.TrimSuffix(string(out), "\n")
	}
	if r.Clocksource, err = clock.Clocksource(e.SSH.FS(ctx, e.Exec, v.Mgmt)); err != nil {
		note(fmt.Errorf("%s: clocksource: %w", v.Name, err))
	}
	if out, err := e.onVM(ctx, v, "sha256sum", "/var/lib/dravoip/install-done"); err != nil {
		note(err)
	} else if r.DpkgSHA256, err = sha256Of(out); err != nil {
		note(fmt.Errorf("%s: install-done: %w", v.Name, err))
	}
	if out, err := e.onVM(ctx, v, "lsmod"); err != nil {
		note(err)
	} else {
		r.Modules = lsmodNames(string(out))
	}
	return r, errors.Join(errs...)
}

// hostSum hashes a boot file on the host as root: ImageDir is not
// readable to the operator.
func (e Env) hostSum(ctx context.Context, what, path string) (string, error) {
	out, err := e.sudo(ctx, "sha256sum", "--", path)
	sum := ""
	if err == nil {
		sum, err = sha256Of(out)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return sum, nil
}

// lsmodNames returns the first column of lsmod without its header.
func lsmodNames(text string) []string {
	var names []string
	for l := range strings.Lines(text) {
		if f := strings.Fields(l); len(f) > 0 && f[0] != "Module" {
			names = append(names, f[0])
		}
	}
	return names
}
