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
	"maps"
	"slices"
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

// dpkgFormat is the dpkg-query format of install-done: with the status,
// so that a package removed but for its configuration does not read as
// installed.
const dpkgFormat = `${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\n`

// PackageFacts reads where node v's Kubernetes packages came from, in three
// layers that each stand alone: the SHA-256 of each signed InRelease, the
// deb hashes the index declares and what dpkg installed. Each layer gives
// one check, which fails as missing when the layer cannot be read and as
// differs when it does not match ver.
func PackageFacts(ctx context.Context, e Env, v lab.VM, ver lab.Versions) (lab.PackageRecord, []lab.Check) {
	var p lab.PackageRecord
	want := []lab.Deb{{Name: "kubeadm", Version: ver.KubeDeb, SHA256: ver.KubeadmDebSHA256},
		{Name: "kubelet", Version: ver.KubeDeb, SHA256: ver.KubeletDebSHA256}, {Name: "kubectl", Version: ver.KubeDeb, SHA256: ver.KubectlDebSHA256},
		{Name: "cri-tools", Version: ver.CRIToolsDeb}, {Name: "kubernetes-cni", Version: ver.KubernetesCNIDeb}}
	check := func(layer string, missing, differs []string) lab.Check {
		c := lab.Check{Name: "packages/" + layer + "/" + v.Name, OK: len(missing)+len(differs) == 0}
		if len(missing) > 0 {
			c.Detail = "missing: " + strings.Join(missing, "; ")
		} else if len(differs) > 0 {
			c.Detail = "differs: " + strings.Join(differs, "; ")
		}
		return c
	}
	var cs []lab.Check

	var missing []string
	out, err := e.onVM(ctx, v, "find", "/var/lib/apt/lists", "-maxdepth", "1", "-name", "*_InRelease", "-exec", "sha256sum", "--", "{}", "+")
	if err != nil {
		missing = append(missing, err.Error())
	} else {
		p.InRelease = map[string]string{}
		for l := range strings.Lines(string(out)) {
			if sum, err := sha256Of([]byte(l)); err == nil {
				_, path, _ := strings.Cut(strings.TrimSuffix(l, "\n"), "  ")
				p.InRelease[path[strings.LastIndexByte(path, '/')+1:]] = sum
			}
		}
		for _, src := range []string{"snapshot.debian.org_", "pkgs.k8s.io_"} {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(p.InRelease)), func(n string) bool { return strings.HasPrefix(n, src) }) {
				missing = append(missing, "no InRelease of "+strings.TrimSuffix(src, "_"))
			}
		}
	}
	cs = append(cs, check("inrelease", missing, nil))

	var differs []string
	missing = nil
	for _, w := range want {
		d, err := e.aptDeb(ctx, v, w.Name, w.Version)
		if err != nil {
			missing = append(missing, err.Error())
			continue
		}
		p.Debs = append(p.Debs, d)
		if w.SHA256 != "" && d.SHA256 != w.SHA256 {
			differs = append(differs, fmt.Sprintf("%s=%s SHA256 %s, pinned %s", w.Name, w.Version, d.SHA256, w.SHA256))
		}
	}
	cs = append(cs, check("deb", missing, differs))

	differs, missing = nil, nil
	args := []string{"dpkg-query", "-W", "-f", dpkgFormat}
	for _, w := range want {
		args = append(args, w.Name)
	}
	out, err = e.onVM(ctx, v, args...)
	if err != nil {
		missing = append(missing, err.Error())
	} else {
		for l := range strings.Lines(string(out)) {
			if f := strings.Split(strings.TrimSuffix(l, "\n"), "\t"); len(f) == 4 && f[0] == "ii " {
				p.Installed = append(p.Installed, lab.Deb{Name: f[1], Version: f[2], Arch: f[3]})
			}
		}
		for _, w := range want {
			i := slices.IndexFunc(p.Installed, func(d lab.Deb) bool { return d.Name == w.Name })
			if i < 0 {
				differs = append(differs, w.Name+" is not installed")
			} else if p.Installed[i].Version != w.Version {
				differs = append(differs, fmt.Sprintf("%s %s installed, pinned %s", w.Name, p.Installed[i].Version, w.Version))
			}
		}
	}
	cs = append(cs, check("installed", missing, differs))
	return p, cs
}

// aptDeb reads the first stanza apt-cache show prints for name=version.
func (e Env) aptDeb(ctx context.Context, v lab.VM, name, version string) (lab.Deb, error) {
	out, err := e.onVM(ctx, v, "apt-cache", "show", name+"="+version)
	if err != nil {
		return lab.Deb{}, err
	}
	stanza, _, _ := strings.Cut(string(out), "\n\n")
	d := lab.Deb{Name: name}
	for l := range strings.Lines(stanza) {
		k, val, _ := strings.Cut(strings.TrimSuffix(l, "\n"), ": ")
		switch k {
		case "Version":
			d.Version = val
		case "Architecture":
			d.Arch = val
		case "SHA256":
			d.SHA256 = val
		}
	}
	if d.Version != version || len(d.SHA256) != 64 {
		return lab.Deb{}, fmt.Errorf("%s: apt-cache show %s=%s has no SHA256 of that version", v.Name, name, version)
	}
	return d, nil
}
