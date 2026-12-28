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
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// domains defines and starts the lab VMs in order, cp first, persistent
// and without autostart. Each domain and its serial log, which libvirt
// makes, are recorded as intent before define.
func domains(ctx context.Context, u *upRun) error {
	dir, err := u.xmlDir()
	if err != nil {
		return err
	}
	for _, vm := range u.e.Lab.VMs {
		name := lab.DomainName(vm.Name)
		uuid, err := lab.VMUUID(vm.Name)
		if err != nil {
			return err
		}
		x, err := lab.DomainXML(lab.DomainInput{VM: vm, Boot: u.rec.Boot, Disk: lab.DiskPath(vm.Name), Seed: lab.SeedPath(vm.Name),
			SerialLog: lab.SerialPath(vm.Name), BuildID: u.rec.BuildID, Commit: commit, DiskCache: u.rec.DiskCache})
		if err != nil {
			return err
		}
		p := filepath.Join(dir, name+".xml")
		if err := os.WriteFile(p, x, 0o600); err != nil {
			return err
		}
		serial := Resource{Kind: KindFile, Name: lab.SerialPath(vm.Name)}
		if err := u.a.Intent(Resource{Kind: KindDomain, Name: name}); err != nil {
			return err
		}
		if err := u.a.Intent(serial); err != nil {
			return err
		}
		if _, err := u.e.virsh(ctx, "define", p); err != nil {
			return err
		}
		if _, err := u.e.virsh(ctx, "start", name); err != nil {
			return fmt.Errorf("%w; if QEMU could not read the 0600 disk or seed, labctl changes no mode or owner, which is the operator's decision", err)
		}
		out, err := u.e.virsh(ctx, "domuuid", name)
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(string(out)); got != uuid {
			return fmt.Errorf("domain %s has UUID %q, not %s", name, got, uuid)
		}
		if err := u.a.Created(Resource{Kind: KindDomain, Name: name, Detail: map[string]string{"uuid": uuid}}); err != nil {
			return err
		}
		if _, err := lstat(serial.Name); err != nil {
			return fmt.Errorf("serial log of %s: %w", name, err)
		}
		if err := u.a.Created(serial); err != nil {
			return err
		}
		if err := u.appArmor(ctx, uuid); err != nil {
			return err
		}
		rec := lab.VMRecord{Name: vm.Name, Domain: name, UUID: uuid, MgmtMAC: lab.MgmtMAC(vm), MediaMAC: lab.MediaMAC(vm),
			MgmtTap: lab.MgmtTap(vm.Name), MediaTap: lab.MediaTap(vm.Name)}
		for _, p := range []string{lab.DiskPath(vm.Name), lab.SeedPath(vm.Name)} {
			f, err := statFile(p)
			if err != nil {
				return err
			}
			if !f.Mode.IsRegular() || f.Mode.Perm() != 0o600 {
				return fmt.Errorf("%s is %v while %s runs, not a 0600 file", p, f.Mode, name)
			}
			rec.Secrets = append(rec.Secrets, lab.SecretFile{Name: path.Base(p), Mode: uint32(f.Mode.Perm()), UID: f.UID, GID: f.GID, When: "after start"})
		}
		u.rec.VMs = append(u.rec.VMs, rec)
	}
	return nil
}

// appArmor records the SHA-256 of the AppArmor profile libvirt made for
// the VM with uuid, and its mode and owner, before the next VM starts. The
// first of a lab UUID are kept across builds; a later build must find the
// same.
func (u *upRun) appArmor(ctx context.Context, uuid string) error {
	p := appArmorDir + "/libvirt-" + uuid
	out, _, err := u.e.Exec(ctx, []string{"sha256sum", "--", p}, nil)
	if err != nil {
		return fmt.Errorf("sha256sum %s: %w", p, err)
	}
	sum, err := sha256Of(out)
	if err != nil {
		return err
	}
	f, err := statFile(p)
	if err != nil {
		return err
	}
	for _, r := range []struct{ path, what, now string }{
		{firstAppArmorPath(u.e.StateDir), "SHA-256", sum}, {firstAccessPath(u.e.StateDir), "mode and owner", accessOf(f)},
	} {
		first, err := readFirst(r.path)
		if err != nil {
			return err
		}
		if old, ok := first[uuid]; ok && old != r.now {
			return fmt.Errorf("%s has %s %s, not %s as first recorded", p, r.what, r.now, old)
		} else if !ok {
			first[uuid] = r.now
			if err := writeFirst(r.path, first); err != nil {
				return err
			}
		}
	}
	if u.rec.AppArmorFirst == nil {
		u.rec.AppArmorFirst = map[string]string{}
	}
	u.rec.AppArmorFirst[uuid] = sum
	return nil
}
