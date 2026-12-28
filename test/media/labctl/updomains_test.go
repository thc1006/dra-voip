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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// bootRecord gives the build the boot files without extracting them,
// and h the disks and seeds, as the phases before would.
func bootRecord(h *fakeHost) upPhase {
	return upPhase{"boot-files", func(_ context.Context, u *upRun) error {
		u.rec.Boot = lab.Boot{Kernel: lab.ImageDir + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64",
			Initrd: lab.ImageDir + "/boot/initrd.img-6.12.118+deb13-cloud-amd64", Cmdline: "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro"}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, vm := range lab.G0b().Names() {
			h.files[lab.DiskPath(vm)] = fakeFile{mode: 0o600}
			h.files[lab.SeedPath(vm)] = fakeFile{mode: 0o600}
		}
		return nil
	}}
}

func TestUpDomains(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	for _, vm := range lab.G0b().Names() {
		name := lab.DomainName(vm)
		h.before[virshKey("define", filepath.Join(e.StateDir, "builds", testBuild, "xml", name+".xml"))] = func() {
			a := load(t, e.StateDir).Pending
			d, _ := recordOf(a, KindDomain, name)
			s, _ := recordOf(a, KindFile, lab.SerialPath(vm))
			if d.Step != StepIntent || s.Step != StepIntent {
				t.Errorf("%s defined before its intent: %+v %+v", name, d, s)
			}
		}
	}
	forUp(t, bootRecord(h), upPhase{"domains", domains})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range h.calls {
		k := strings.TrimPrefix(strings.Join(c, " "), virshKey())
		if strings.HasPrefix(k, "define ") || strings.HasPrefix(k, "start ") || strings.Contains(k, "autostart") {
			got = append(got, strings.Fields(k)[0]+" "+filepath.Base(strings.Fields(k)[1]))
		}
	}
	var want []string
	for _, vm := range lab.G0b().Names() {
		want = append(want, "define "+lab.DomainName(vm)+".xml", "start "+lab.DomainName(vm))
	}
	if !slices.Equal(got, want) {
		t.Errorf("virsh %q", got)
	}
	s := load(t, e.StateDir)
	for _, vm := range lab.G0b().Names() {
		u, _ := lab.VMUUID(vm)
		d, _ := recordOf(s.Current, KindDomain, lab.DomainName(vm))
		f, _ := recordOf(s.Current, KindFile, lab.SerialPath(vm))
		if d.Step != StepCreated || d.Detail["uuid"] != u || f.Step != StepCreated {
			t.Errorf("%s recorded %+v %+v", vm, d, f)
		}
		if h.domains[lab.DomainName(vm)].state != "running" {
			t.Errorf("%s is %s", vm, h.domains[lab.DomainName(vm)].state)
		}
	}
	// Only the serial logs are made here; disks and seeds are left out.
	for p := range h.files {
		if !strings.HasSuffix(p, "-serial.log") {
			delete(h.files, p)
		}
	}
	h.files[lab.ImageDir] = fakeFile{mode: fs.ModeDir | 0o711}
	if err := s.Current.Intent(Resource{Kind: KindDir, Name: lab.ImageDir}); err != nil {
		t.Fatal(err)
	}
	f, err := Discover(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := Classify(context.Background(), e, f, s); err != nil || len(v.Foreign)+len(v.Unknown) != 0 || len(v.Owned) != 11 {
		t.Errorf("classify %+v %v", v, err)
	}
}

// build.json names the disk cache only when one is set, and each VM's
// disk, not its seed, gets it.
func TestUpDomainsDiskCache(t *testing.T) {
	for cache, n := range map[string]int{"": 0, lab.DiskCacheUnsafe: 1} {
		h := newFakeHost(t)
		newHostReads(t, h)
		e := upEnv(h)
		e.Exec = newTools(h).exec
		forUp(t, bootRecord(h), upPhase{"domains", domains})
		if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip", DiskCache: cache}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json"))
		if err != nil || strings.Count(string(b), "diskCache") != n || strings.Count(string(b), `"diskCache": "unsafe"`) != n {
			t.Errorf("cache %q: build.json, want %d diskCache unsafe: %v\n%s", cache, n, err, b)
		}
		for _, vm := range lab.G0b().Names() {
			if x := h.domains[lab.DomainName(vm)].xml; strings.Count(x, "cache=") != n || strings.Count(x, `cache="unsafe"`) != n {
				t.Errorf("cache %q: %s domain XML:\n%s", cache, vm, x)
			}
		}
	}
}

func TestUpDomainStartFails(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	h.fail[virshKey("start", "dravoip-lab-worker-b")] = &lab.ExitError{Code: 1, Stderr: "Could not open '" + lab.DiskPath("worker-b") + "': Permission denied"}
	forUp(t, bootRecord(h), upPhase{"domains", domains})
	_, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "labctl changes no mode or owner") || strings.Contains(err.Error(), "pending measurement") {
		t.Errorf("up: %v", err)
	}
	starts := 0
	for _, c := range h.calls {
		k := strings.Join(c, " ")
		if strings.Contains(k, "chmod") || strings.Contains(k, "chown") || k == virshKey("define", "dravoip-lab-ua-1") {
			t.Errorf("after the failed start: %q", k)
		}
		if k == virshKey("start", "dravoip-lab-worker-b") {
			starts++
		}
	}
	if starts != 1 || slices.ContainsFunc(h.calls, func(c []string) bool { return strings.HasSuffix(strings.Join(c, " "), "dravoip-lab-ua-1.xml") }) {
		t.Errorf("worker-b started %d times, or up went on", starts)
	}
}

// throughDomains are the phases that make files, networks, the table
// and the domains.
var throughDomains = append(slices.Clone(throughSeeds), upPhase{"networks", networks}, upPhase{"table", table}, upPhase{"domains", domains})

func TestUpDomainFileOwnership(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	e, _, err := upWith(t, h, UpOptions{BaseImage: baseImage(t), VMUser: "dravoip"}, throughDomains...)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct{ VMs []lab.VMRecord }
	if err := readJSONLoose(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.VMs) != 5 {
		t.Fatalf("VMs %+v", rec.VMs)
	}
	for _, v := range rec.VMs {
		if len(v.Secrets) != 2 || v.Secrets[0].Name != v.Name+".qcow2" || v.Secrets[1].Name != v.Name+"-seed.iso" {
			t.Errorf("%s secrets %+v", v.Name, v.Secrets)
		}
		for _, s := range v.Secrets {
			if s.Mode != 0o600 || s.UID != 64055 || s.When != "after start" {
				t.Errorf("%s %+v", v.Name, s)
			}
		}
		if v.MediaTap != "lm-"+v.Name || v.Domain != lab.DomainName(v.Name) {
			t.Errorf("%+v", v)
		}
	}
}

func TestUpAppArmorFirst(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	cpUUID, _ := lab.VMUUID("cp")
	h.before[virshKey("start", "dravoip-lab-worker-a")] = func() {
		if first, err := readFirst(firstAppArmorPath(e.StateDir)); err != nil || first[cpUUID] != sha256Hex("profile of "+cpUUID+"\n") {
			t.Errorf("cp's profile not recorded before the next start: %v %v", first, err)
		}
	}
	forUp(t, bootRecord(h), upPhase{"domains", domains})
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
	// A later build must find the same profile, with the same mode.
	ua2, _ := lab.VMUUID("ua-2")
	first, _ := readFirst(firstAppArmorPath(e.StateDir))
	other := maps.Clone(first)
	other[ua2] = strings.Repeat("e", 64)
	for _, tc := range []struct {
		first map[string]string
		mode  fs.FileMode
		want  string
	}{
		{other, 0o644, "not " + strings.Repeat("e", 64) + " as first recorded"},
		{first, 0o664, "has mode and owner -rw-rw-r-- 0:0, not -rw-r--r-- 0:0 as first recorded"},
	} {
		if err := writeFirst(firstAppArmorPath(e.StateDir), tc.first); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"current", "pending", "builds/" + otherBuild} {
			_ = os.RemoveAll(filepath.Join(e.StateDir, p))
		}
		h2 := newFakeHost(t)
		newHostReads(t, h2)
		h2.files[appArmorDir+"/libvirt-"+ua2] = fakeFile{mode: tc.mode}
		e2 := upEnv(h2)
		e2.StateDir = e.StateDir
		e2.Exec = newTools(h2).exec
		newBuildID = func(time.Time) (string, error) { return otherBuild, nil }
		upPhases = []upPhase{bootRecord(h2), {"domains", domains}}
		if _, err := Up(context.Background(), e2, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("up: %v, want %s", err, tc.want)
		}
	}
}

func TestUpRecordsHostStateAroundEachPhase(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	e, _, err := upWith(t, h, UpOptions{BaseImage: baseImage(t), VMUser: "dravoip"}, throughDomains...)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct{ HostStates []lab.HostState }
	if err := readJSONLoose(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	want := []string{"before:prereq"}
	for _, p := range throughDomains {
		want = append(want, "before:"+p.name, "after:"+p.name)
	}
	var got []string
	for _, s := range rec.HostStates {
		got = append(got, s.Phase)
		p := strings.Replace(s.Phase, ":", "-", 1)
		if _, err := os.Stat(filepath.Join(e.StateDir, "builds", testBuild, "host", "ruleset-"+p+".txt")); err != nil {
			t.Error(err)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("host states %q", got)
	}
}

func TestUpDomainSerialLogMissing(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	tl.noSerial = map[string]bool{"worker-a": true}
	e.Exec = tl.exec
	forUp(t, bootRecord(h), upPhase{"domains", domains})
	_, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "serial log of dravoip-lab-worker-a") {
		t.Errorf("up: %v", err)
	}
	if r, _ := recordOf(load(t, e.StateDir).Pending, KindFile, lab.SerialPath("worker-a")); r.Step != StepIntent {
		t.Errorf("serial log recorded %+v", r)
	}
}

func TestUpDomainSeedLoosened(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	tl.afterStart = map[string]fs.FileMode{lab.SeedPath("worker-b"): 0o644}
	e.Exec = tl.exec
	forUp(t, bootRecord(h), upPhase{"domains", domains})
	_, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), lab.SeedPath("worker-b")+" is -rw-r--r-- while dravoip-lab-worker-b runs") {
		t.Errorf("up: %v", err)
	}
	if s := load(t, e.StateDir); buildOf(s.Pending) != testBuild+"/failed" || s.Pending.StateFile.Phase != "domains" {
		t.Errorf("pending %s", buildOf(s.Pending))
	}
	if slices.ContainsFunc(h.calls, func(c []string) bool {
		return strings.Join(c, " ") == virshKey("define", filepath.Join(e.StateDir, "builds", testBuild, "xml", "dravoip-lab-ua-1.xml"))
	}) {
		t.Error("went on after a seed others can read")
	}
}
