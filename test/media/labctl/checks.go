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
	"io/fs"
	"os"
	"strings"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// hostRoot is the lab host's root for reads that need no command; tests
// replace it.
var hostRoot fs.FS = os.DirFS("/")

// Checks reads the facts of every lab VM into rec and checks the built
// lab against what it was built from, adding one lab.Check per item to
// rec.Checks. It runs every check and fails if any did.
func Checks(ctx context.Context, e Env, rec *lab.BuildRecord) error {
	rec.VMs = nil
	add := func(cs ...lab.Check) { rec.Checks = append(rec.Checks, cs...) }
	for _, v := range e.Lab.VMs {
		r, err := VMFacts(ctx, e, v)
		if err != nil {
			add(lab.Check{Name: "facts/" + v.Name, Detail: err.Error()})
		}
		if v.Role != lab.RoleUA {
			var cs []lab.Check
			r.Packages, cs = PackageFacts(ctx, e, v, rec.Versions)
			add(cs...)
			add(NodeProvenance(ctx, e, v, rec.Versions, &r.Packages)...)
		}
		rec.VMs = append(rec.VMs, r)
	}
	for _, check := range []func(context.Context, Env, *lab.BuildRecord) []lab.Check{
		checkClocksource, checkBoot,
	} {
		add(check(ctx, e, rec)...)
	}
	var bad []string
	for _, c := range rec.Checks {
		if !c.OK {
			bad = append(bad, c.Name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("build checks failed: %s", strings.Join(bad, ", "))
	}
	return nil
}

func result(name string, err error) lab.Check {
	if err != nil {
		return lab.Check{Name: name, Detail: err.Error()}
	}
	return lab.Check{Name: name, OK: true}
}

// checkClocksource wants kvm-clock on the host and in every VM.
func checkClocksource(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	is := func(cs string, err error) error {
		if err == nil && cs != "kvm-clock" {
			err = fmt.Errorf("clocksource %s, want kvm-clock", cs)
		}
		return err
	}
	cs := []lab.Check{result("clocksource/"+lab.HostRole, is(clock.Clocksource(hostRoot)))}
	for _, v := range rec.VMs {
		if v.Clocksource != "" {
			cs = append(cs, result("clocksource/"+v.Name, is(v.Clocksource, nil)))
		}
	}
	return cs
}

// checkBoot wants each VM to run the kernel and command line taken from
// the base image, both command lines normalized alike.
func checkBoot(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	release, _ := strings.CutPrefix(rec.Grub.Kernel[strings.LastIndexByte(rec.Grub.Kernel, '/')+1:], "vmlinuz-")
	var cs []lab.Check
	for _, v := range rec.VMs {
		if v.Boot.Release == "" {
			continue // VMFacts failed
		}
		base := lab.BootRecord{VM: v.Name, Boot: rec.Boot, KernelSHA256: rec.KernelSHA256, InitrdSHA256: rec.InitrdSHA256,
			Release: release, ProcCmdline: lab.NormalizeCmdline(rec.Grub.Cmdline)}
		base.Cmdline = lab.NormalizeCmdline(base.Cmdline)
		got := v.Boot
		got.Cmdline, got.ProcCmdline = lab.NormalizeCmdline(got.Cmdline), lab.NormalizeCmdline(got.ProcCmdline)
		var err error
		if d := lab.CheckBoot(base, got); len(d) > 0 {
			err = errors.New(strings.Join(d, "; "))
		}
		cs = append(cs, result("boot/"+v.Name, err))
	}
	return cs
}
