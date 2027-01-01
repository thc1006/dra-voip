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
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	testCmdline = "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro console=tty0 console=ttyS0,115200"
	kernelSum   = "1111111111111111111111111111111111111111111111111111111111111111"
	initrdSum   = "2222222222222222222222222222222222222222222222222222222222222222"
	doneSum     = "3333333333333333333333333333333333333333333333333333333333333333"
)

var testBoot = lab.Boot{
	Kernel:  lab.ImageDir + "/boot/vmlinuz-" + bootVersion,
	Initrd:  lab.ImageDir + "/boot/initrd.img-" + bootVersion,
	Cmdline: testCmdline,
}

// labVMs makes h a built lab: the five domains boot testBoot and every VM
// answers the fact reads.
func (h *vmHost) labVMs() {
	for _, v := range lab.G0b().VMs {
		u, _ := lab.VMUUID(v.Name)
		x, err := lab.DomainXML(lab.DomainInput{VM: v, Boot: testBoot, Disk: lab.DiskPath(v.Name), Seed: lab.SeedPath(v.Name),
			SerialLog: lab.SerialPath(v.Name), BuildID: "b1", Commit: testCommit})
		if err != nil {
			h.t.Fatal(err)
		}
		h.domains[lab.DomainName(v.Name)] = &fakeDomain{uuid: u, state: "running", persistent: true, xml: string(x)}
		h.run[v.Name+" uname -r"] = bootVersion + "\n"
		h.run[v.Name+" cat /proc/cmdline"] = testCmdline + "\n"
		h.run[v.Name+" sha256sum /var/lib/dravoip/install-done"] = doneSum + "  /var/lib/dravoip/install-done\n"
		h.run[v.Name+" lsmod"] = "Module                  Size  Used by\nvxlan                 155648  0\noverlay               200704  0\n"
		h.vmFiles[v.Name+" /sys/devices/system/clocksource/clocksource0/current_clocksource"] = "kvm-clock\n"
	}
	h.out[sudoKey("sha256sum", "--", testBoot.Kernel)] = kernelSum + "  " + testBoot.Kernel + "\n"
	h.out[sudoKey("sha256sum", "--", testBoot.Initrd)] = initrdSum + "  " + testBoot.Initrd + "\n"
}

func TestVMFacts(t *testing.T) {
	h := newVMHost(t)
	h.labVMs()
	v, _ := h.env().Lab.VM("ua-2")
	got, err := VMFacts(t.Context(), h.env(), v)
	if err != nil {
		t.Fatal(err)
	}
	want := lab.VMRecord{
		Name: "ua-2", Domain: "dravoip-lab-ua-2", UUID: "6e4b6a9b-0d6f-54e7-a025-1d5992e153b4",
		MgmtMAC: "52:54:00:4e:00:16", MediaMAC: "52:54:00:4d:00:16", MgmtTap: "lg-ua-2", MediaTap: "lm-ua-2",
		Boot: lab.BootRecord{VM: "ua-2", Boot: testBoot, KernelSHA256: kernelSum, InitrdSHA256: initrdSum,
			Release: bootVersion, ProcCmdline: testCmdline},
		Clocksource: "kvm-clock", GenID: true, DpkgSHA256: doneSum, Modules: []string{"vxlan", "overlay"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("VMFacts\n%+v\nwant\n%+v", got, want)
	}
}

func TestVMFactsFails(t *testing.T) {
	for _, key := range []string{"uname -r", "cat /proc/cmdline", "sha256sum /var/lib/dravoip/install-done", "lsmod"} {
		h := newVMHost(t)
		h.labVMs()
		h.vmFail["cp "+key] = &lab.ExitError{Code: 255}
		v, _ := h.env().Lab.VM("cp")
		if _, err := VMFacts(t.Context(), h.env(), v); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s fails: err = %v", key, err)
		}
	}
	h := newVMHost(t)
	h.labVMs()
	delete(h.vmFiles, "cp /sys/devices/system/clocksource/clocksource0/current_clocksource")
	h.fail[sudoKey("sha256sum", "--", testBoot.Initrd)] = errors.New("denied")
	v, _ := h.env().Lab.VM("cp")
	if _, err := VMFacts(t.Context(), h.env(), v); err == nil || !strings.Contains(err.Error(), "clocksource") || !strings.Contains(err.Error(), "initrd") {
		t.Errorf("err = %v, want both failures", err)
	}
}

const (
	inReleaseCmd = "find /var/lib/apt/lists -maxdepth 1 -name *_InRelease -exec sha256sum -- {} +"
	dpkgCmd      = "dpkg-query -W -f " + dpkgFormat + " kubeadm kubelet kubectl cri-tools kubernetes-cni"
)

// labPackages makes node vm answer the package reads as installed from
// the pinned versions.
func (h *vmHost) labPackages(vm string) {
	v := lab.DefaultVersions()
	h.run[vm+" "+inReleaseCmd] = strings.Repeat("4", 64) + "  /var/lib/apt/lists/snapshot.debian.org_archive_debian_20261201T000000Z_dists_trixie_InRelease\n" +
		strings.Repeat("5", 64) + "  /var/lib/apt/lists/pkgs.k8s.io_core:_stable:_v1.38_deb_InRelease\n"
	var dpkg strings.Builder
	for _, p := range []struct{ name, ver, sum string }{
		{"kubeadm", v.KubeDeb, v.KubeadmDebSHA256}, {"kubelet", v.KubeDeb, v.KubeletDebSHA256}, {"kubectl", v.KubeDeb, v.KubectlDebSHA256},
		{"cri-tools", v.CRIToolsDeb, v.CRIToolsSHA256}, {"kubernetes-cni", v.KubernetesCNIDeb, v.KubernetesCNISHA256},
	} {
		h.run[vm+" apt-cache show "+p.name+"="+p.ver] = "Package: " + p.name + "\nVersion: " + p.ver + "\nArchitecture: amd64\nSHA256: " + p.sum + "\n\n"
		dpkg.WriteString("ii \t" + p.name + "\t" + p.ver + "\tamd64\n")
	}
	h.run[vm+" "+dpkgCmd] = dpkg.String()
}

func failed(cs []lab.Check) []string {
	var out []string
	for _, c := range cs {
		if !c.OK {
			out = append(out, c.Name+": "+c.Detail)
		}
	}
	return out
}

func TestPackageFacts(t *testing.T) {
	h := newVMHost(t)
	h.labPackages("worker-a")
	v, _ := h.env().Lab.VM("worker-a")
	p, cs := PackageFacts(t.Context(), h.env(), v, lab.DefaultVersions())
	if f := failed(cs); len(f) != 0 || len(cs) != 3 {
		t.Errorf("checks %+v, failed %q", cs, f)
	}
	if len(p.InRelease) != 2 || len(p.Debs) != 5 || len(p.Installed) != 5 || p.Debs[0].SHA256 != lab.DefaultVersions().KubeadmDebSHA256 {
		t.Errorf("record %+v", p)
	}
}

func TestPackageFactsDiffer(t *testing.T) {
	h := newVMHost(t)
	h.labPackages("cp")
	h.run["cp apt-cache show kubelet=1.38.0-1.1"] = "Package: kubelet\nVersion: 1.38.0-1.1\nArchitecture: amd64\nSHA256: " + strings.Repeat("9", 64) + "\n"
	h.run["cp "+dpkgCmd] = strings.Replace(h.run["cp "+dpkgCmd], "ii \tkubectl", "rc \tkubectl", 1)
	v, _ := h.env().Lab.VM("cp")
	_, cs := PackageFacts(t.Context(), h.env(), v, lab.DefaultVersions())
	f := failed(cs)
	if len(f) != 2 || !strings.Contains(f[0], "differs") || !strings.Contains(f[0], "kubelet") || !strings.Contains(f[1], "kubectl") {
		t.Errorf("failed %q, want the kubelet hash and kubectl not installed", f)
	}
}

func TestPackageFactsOtherHash(t *testing.T) {
	ver := lab.DefaultVersions()
	for _, d := range []lab.Deb{
		{Name: "cri-tools", Version: ver.CRIToolsDeb, SHA256: ver.CRIToolsSHA256},
		{Name: "kubernetes-cni", Version: ver.KubernetesCNIDeb, SHA256: ver.KubernetesCNISHA256},
	} {
		h := newVMHost(t)
		h.labPackages("cp")
		show, other := "cp apt-cache show "+d.Name+"="+d.Version, strings.Repeat("9", 64)
		h.run[show] = strings.Replace(h.run[show], d.SHA256, other, 1)
		v, _ := h.env().Lab.VM("cp")
		_, cs := PackageFacts(t.Context(), h.env(), v, ver)
		want := []string{"packages/deb/cp: differs: " + d.Name + "=" + d.Version + " SHA256 " + other + ", pinned " + d.SHA256}
		if f := failed(cs); !slices.Equal(f, want) {
			t.Errorf("%s: failed %q, want %q", d.Name, f, want)
		}
	}
}

// TestPackageFactsNoPin checks a lab whose build.json has no hash for a package.
func TestPackageFactsNoPin(t *testing.T) {
	h := newVMHost(t)
	h.labPackages("cp")
	ver := lab.DefaultVersions()
	ver.CRIToolsSHA256, ver.KubernetesCNISHA256 = "", ""
	v, _ := h.env().Lab.VM("cp")
	if _, cs := PackageFacts(t.Context(), h.env(), v, ver); len(failed(cs)) != 0 {
		t.Errorf("failed %q, want none", failed(cs))
	}
}

func TestProvenanceMissingLayer(t *testing.T) {
	for i, key := range []string{inReleaseCmd, "apt-cache show kubeadm=1.38.0-1.1", dpkgCmd} {
		h := newVMHost(t)
		h.labPackages("cp")
		h.vmFail["cp "+key] = &lab.ExitError{Code: 255}
		v, _ := h.env().Lab.VM("cp")
		_, cs := PackageFacts(t.Context(), h.env(), v, lab.DefaultVersions())
		if f := failed(cs); len(f) != 1 || !strings.Contains(f[0], "missing") || cs[i].OK {
			t.Errorf("%s fails: failed %q", key, f)
		}
	}
}

const (
	keyCmd    = "sh -c " + keyScript + " sh /etc/apt/keyrings/kubernetes.asc"
	imagesCmd = "kubeadm config images list --kubernetes-version v1.38.0"
	crictlCmd = "sudo -n crictl images -o json"
	keySum    = "8888888888888888888888888888888888888888888888888888888888888888"
)

// keyColons is gpg --show-keys --with-colons output of the pinned key
// expiring at expires (epoch seconds).
func keyColons(fpr string, expires int64) string {
	return fmt.Sprintf("pub:-:2048:1:234654DA9A296436:1661477624:%d::-:::scESC::::::23::0:\nfpr:::::::::%s:\nuid:-::::1661477624::A::isv:kubernetes <...>::::::::::0:\n", expires, fpr)
}

// labNodeImages makes node vm answer the key and image reads; a worker
// has only kube-proxy and pause.
func (h *vmHost) labNodeImages(vm string) {
	h.run[vm+" "+keyCmd] = keySum + "\n" + keyColons(lab.DefaultVersions().K8sKeyFingerprint, 1798507224)
	h.run[vm+" "+imagesCmd] = "registry.k8s.io/kube-apiserver:v1.38.0\nregistry.k8s.io/kube-proxy:v1.38.0\nregistry.k8s.io/pause:3.10.2\n"
	img := func(ref, d string) string {
		repo, _, _ := strings.Cut(ref, ":")
		return fmt.Sprintf(`{"id":"sha256:%s","repoTags":[%q],"repoDigests":["%s@sha256:%s"],"size":"1"}`, strings.Repeat(d, 64), ref, repo, strings.Repeat(d+"0", 32))
	}
	list := []string{img("registry.k8s.io/kube-proxy:v1.38.0", "b"), img("registry.k8s.io/pause:3.10.2", "c"), img("docker.io/library/relay:g0", "e")}
	if vm == "cp" {
		list = append(list, img("registry.k8s.io/kube-apiserver:v1.38.0", "a"))
	}
	h.run[vm+" "+crictlCmd] = `{"images":[` + strings.Join(list, ",") + `]}`
}

func TestNodeProvenance(t *testing.T) {
	for _, vm := range []string{"cp", "worker-b"} {
		h := newVMHost(t)
		h.labNodeImages(vm)
		v, _ := h.env().Lab.VM(vm)
		var p lab.PackageRecord
		if f := failed(NodeProvenance(t.Context(), h.env(), v, lab.DefaultVersions(), &p)); len(f) != 0 {
			t.Errorf("%s: failed %q", vm, f)
		}
		want := map[string]int{"cp": 3, "worker-b": 2}[vm]
		if p.KeyFingerprint != lab.DefaultVersions().K8sKeyFingerprint || p.KeyBytesSHA256 != keySum || p.KeyExpiry.Unix() != 1798507224 ||
			len(p.KubeadmImages) != want || p.KubeadmImages[len(p.KubeadmImages)-1].ConfigDigest != "sha256:"+strings.Repeat("c", 64) {
			t.Errorf("%s: record %+v", vm, p)
		}
	}
}

func TestKeyRenewalSameFingerprint(t *testing.T) {
	h := newVMHost(t)
	h.labNodeImages("cp")
	h.run["cp "+keyCmd] = strings.Repeat("9", 64) + "\n" + keyColons(lab.DefaultVersions().K8sKeyFingerprint, 1830000000)
	v, _ := h.env().Lab.VM("cp")
	var p lab.PackageRecord
	if f := failed(NodeProvenance(t.Context(), h.env(), v, lab.DefaultVersions(), &p)); len(f) != 0 {
		t.Errorf("failed %q", f)
	}
	if p.KeyBytesSHA256 != strings.Repeat("9", 64) || p.KeyExpiry.Unix() != 1830000000 {
		t.Errorf("record %+v, want the renewed key", p)
	}
}

func TestKeyDifferentFingerprint(t *testing.T) {
	h := newVMHost(t)
	h.labNodeImages("cp")
	h.run["cp "+keyCmd] = keySum + "\n" + keyColons("0000000000000000000000000000000000000000", 1830000000)
	v, _ := h.env().Lab.VM("cp")
	var p lab.PackageRecord
	if f := failed(NodeProvenance(t.Context(), h.env(), v, lab.DefaultVersions(), &p)); len(f) != 1 || !strings.Contains(f[0], "differs") {
		t.Errorf("failed %q, want the key to differ", f)
	}
}

func TestNodeProvenanceMissing(t *testing.T) {
	for name, mod := range map[string]func(h *vmHost){
		"key read":   func(h *vmHost) { h.vmFail["cp "+keyCmd] = &lab.ExitError{Code: 255} },
		"two pub":    func(h *vmHost) { h.run["cp "+keyCmd] += "pub:-:2048:1:X:1:2::-:::scESC::::::23::0:\n" },
		"image list": func(h *vmHost) { h.vmFail["cp "+imagesCmd] = &lab.ExitError{Code: 1} },
		"crictl":     func(h *vmHost) { h.vmFail["cp "+crictlCmd] = &lab.ExitError{Code: 1} },
		"cp lacks an image": func(h *vmHost) {
			h.run["cp "+crictlCmd] = strings.Replace(h.run["cp "+crictlCmd], "kube-apiserver:", "kube-apiserver-x:", 1)
		},
	} {
		h := newVMHost(t)
		h.labNodeImages("cp")
		mod(h)
		v, _ := h.env().Lab.VM("cp")
		var p lab.PackageRecord
		if f := failed(NodeProvenance(t.Context(), h.env(), v, lab.DefaultVersions(), &p)); len(f) != 1 || !strings.Contains(f[0], "missing") {
			t.Errorf("%s: failed %q, want one missing", name, f)
		}
	}
}

func TestInstalledAbbrev(t *testing.T) {
	for _, tc := range []struct {
		abbrev string
		want   bool
	}{
		{"ii ", true},
		{"hi ", true},
		{"rc ", false},
		{"iU ", false},
		{"iF ", false},
		{"hiR", false},
		{"in ", false},
		{"ii", false},
		{"", false},
	} {
		if got := installedAbbrev(tc.abbrev); got != tc.want {
			t.Errorf("installedAbbrev(%q) = %v, want %v", tc.abbrev, got, tc.want)
		}
	}
}

// TestPackageFactsHeld reads dpkg-query output from a lab node where
// install.sh held the packages.
func TestPackageFactsHeld(t *testing.T) {
	h := newVMHost(t)
	h.labPackages("cp")
	h.run["cp "+dpkgCmd] = "hi \tcri-tools\t1.38.0-1.1\tamd64\n" +
		"hi \tkubeadm\t1.38.0-1.1\tamd64\n" +
		"hi \tkubectl\t1.38.0-1.1\tamd64\n" +
		"hi \tkubelet\t1.38.0-1.1\tamd64\n" +
		"hi \tkubernetes-cni\t1.9.1-1.1\tamd64\n"
	v, _ := h.env().Lab.VM("cp")
	p, cs := PackageFacts(t.Context(), h.env(), v, lab.DefaultVersions())
	if f := failed(cs); len(f) != 0 || len(p.Installed) != 5 {
		t.Errorf("failed %q, installed %d, want none failed and 5 installed", f, len(p.Installed))
	}
}
