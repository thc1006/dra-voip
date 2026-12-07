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
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// hostRoot is the lab host's root for reads that need no command; tests
// replace it.
var hostRoot fs.FS = os.DirFS("/")

// keyWarning is how close to its expiry the pkgs.k8s.io key gets a
// warning in the build checks.
const keyWarning = 14 * 24 * time.Hour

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
		checkClocksource, checkBoot, checkTimesync, checkKey,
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

// checkTimesync wants chronyd alone to set the clock of each VM:
// systemd-timesyncd neither installed nor active, chrony active. A query
// that fails otherwise than as documented is unknown, so a failure.
func checkTimesync(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		out, err := e.onVM(ctx, v, "dpkg-query", "-W", "-f=${db:Status-Abbrev}", "systemd-timesyncd")
		exit, isExit := errors.AsType[*lab.ExitError](err)
		switch {
		case err == nil && len(out) >= 2 && out[1] == 'i':
			err = fmt.Errorf("systemd-timesyncd is installed (%q)", out)
		case err == nil && len(out) >= 2:
		case isExit && exit.Code == 1 && len(out) == 0:
			err = nil // dpkg has no record of it
		case err == nil:
			err = fmt.Errorf("dpkg-query printed %q", out)
		}
		if err == nil {
			_, err = e.onVM(ctx, v, "systemctl", "is-active", "systemd-timesyncd")
			if exit, ok := errors.AsType[*lab.ExitError](err); ok && exit.Code != 255 {
				err = nil
			} else if err == nil {
				err = errors.New("systemd-timesyncd is active")
			}
		}
		if err == nil {
			_, err = e.onVM(ctx, v, "systemctl", "is-active", "chrony")
		}
		cs = append(cs, result("timesync/"+v.Name, err))
	}
	return cs
}

// checkKey wants the pinned key fingerprint in each node's install-done
// and records the key's hash and earliest expiry; one closer than
// keyWarning is a warning, not a failure.
func checkKey(ctx context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		if v.Role == lab.RoleUA {
			continue
		}
		out, err := e.onVM(ctx, v, "cat", "/var/lib/dravoip/install-done")
		var fpr, sum string
		expires := int64(-1)
		for l := range strings.Lines(string(out)) {
			for _, f := range strings.Fields(l) {
				k, val, _ := strings.Cut(f, "=")
				switch k {
				case "DRAVOIP_K8S_KEY_FINGERPRINT":
					fpr = val
				case "k8s_key_sha256":
					sum = val
				case "k8s_key_expires":
					expires, _ = strconv.ParseInt(val, 10, 64)
				}
			}
		}
		if err == nil && (fpr != rec.Versions.K8sKeyFingerprint || expires <= 0 || sum == "") {
			err = fmt.Errorf("install-done has key %q, SHA-256 %q, expiry %d; want %s", fpr, sum, expires, rec.Versions.K8sKeyFingerprint)
		}
		if err == nil && (rec.KeyExpiry.IsZero() || time.Unix(expires, 0).Before(rec.KeyExpiry)) {
			rec.KeyExpiry, rec.KeySHA256 = time.Unix(expires, 0).UTC(), sum
		}
		cs = append(cs, result("key/"+v.Name, err))
	}
	if left := rec.KeyExpiry.Sub(e.Now()); !rec.KeyExpiry.IsZero() && left < keyWarning {
		cs = append(cs, lab.Check{Name: "key/expiry", OK: true, Detail: fmt.Sprintf("warning: the pkgs.k8s.io key expires on %s", rec.KeyExpiry.Format(time.RFC3339))})
	}
	return cs
}
