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
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// bootRecord gives the build the boot files without extracting them.
var bootRecord = upPhase{"boot-files", func(_ context.Context, u *upRun) error {
	u.rec.Boot = lab.Boot{Kernel: lab.ImageDir + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64",
		Initrd: lab.ImageDir + "/boot/initrd.img-6.12.118+deb13-cloud-amd64", Cmdline: "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro"}
	return nil
}}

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
	forUp(t, bootRecord, upPhase{"domains", domains})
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
	// Serial logs are lab files; the rest of the files are not made here.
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

func TestUpDomainStartFails(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	h.fail[virshKey("start", "dravoip-lab-worker-b")] = &lab.ExitError{Code: 1, Stderr: "Could not open '" + lab.DiskPath("worker-b") + "': Permission denied"}
	forUp(t, bootRecord, upPhase{"domains", domains})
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
