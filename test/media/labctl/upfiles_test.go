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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	testKernel = lab.ImageDir + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64"
	testInitrd = lab.ImageDir + "/boot/initrd.img-6.12.118+deb13-cloud-amd64"
)

// upWith runs Up on h with the fake tools and the given phases.
func upWith(t *testing.T, h *fakeHost, o UpOptions, phases ...upPhase) (Env, *tools, error) {
	t.Helper()
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	e.Exec = tl.exec
	forUp(t, phases...)
	_, err := Up(context.Background(), e, o)
	return e, tl, err
}

func TestUpBootFiles(t *testing.T) {
	h := newFakeHost(t)
	base := baseImage(t)
	e, tl, err := upWith(t, h, UpOptions{BaseImage: base, VMUser: "dravoip"}, upPhase{"boot-files", bootFiles})
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(e.StateDir, "builds", testBuild, "work")
	var rec struct {
		Boot                       lab.Boot
		KernelSHA256, InitrdSHA256 string
		BaseImage                  struct{ Name, SHA512 string }
	}
	if err := readJSONLoose(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Boot.Kernel != testKernel || rec.Boot.Initrd != testInitrd || !strings.HasPrefix(rec.Boot.Cmdline, "root=PARTUUID=1593293c") ||
		rec.KernelSHA256 != sha256Hex("file /boot/vmlinuz-6.12.118+deb13-cloud-amd64") ||
		rec.InitrdSHA256 != sha256Hex("file /boot/initrd.img-6.12.118+deb13-cloud-amd64") || rec.BaseImage.Name != lab.BaseImageName {
		t.Errorf("record %+v", rec)
	}
	for p, mode := range map[string]fs.FileMode{lab.ImageDir: fs.ModeDir | 0o711, lab.ImageDir + "/boot": fs.ModeDir | 0o711, testKernel: 0o644, testInitrd: 0o644} {
		if h.files[p].mode != mode {
			t.Errorf("%s mode %v", p, h.files[p].mode)
		}
	}
	for _, f := range []string{"base.raw", "p1.img"} {
		if _, err := os.Stat(filepath.Join(work, f)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left: %v", f, err)
		}
	}
	want := []string{sudoKey("install", "-d", "-m", "0711", lab.ImageDir), sudoKey("install", "-d", "-m", "0711", lab.ImageDir+"/boot"),
		sudoKey("install", "-m", "0644", "-o", "root", "-g", "root", filepath.Join(work, "vmlinuz"), testKernel)}
	for _, w := range want {
		if !slices.ContainsFunc(h.calls, func(c []string) bool { return strings.Join(c, " ") == w }) {
			t.Errorf("no %q", w)
		}
	}
	s := load(t, e.StateDir)
	for _, name := range []string{lab.ImageDir, lab.ImageDir + "/boot", testKernel, testInitrd} {
		if i := slices.IndexFunc(s.Current.Inventory.Resources, func(r Resource) bool { return r.Name == name }); i < 0 ||
			s.Current.Inventory.Resources[i].Step != StepCreated {
			t.Errorf("%s not recorded created", name)
		}
	}
	if len(tl.sums) != 2 {
		t.Errorf("installed %v", tl.sums)
	}
}

// intentFirst wraps e.Exec so that every root install checks that its
// target is recorded as intent in the build's inventory.
func intentFirst(t *testing.T, e *Env) {
	exec := e.Exec
	dir := e.StateDir
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if len(argv) > 3 && argv[0] == "sudo" && argv[3] == "install" {
			s := load(t, dir)
			target := argv[len(argv)-1]
			if s.Pending == nil || !slices.ContainsFunc(s.Pending.Inventory.Resources, func(r Resource) bool {
				return r.Name == target && r.Step == StepIntent
			}) {
				t.Errorf("%s is not recorded as intent before install", target)
			}
		}
		return exec(ctx, argv, stdin)
	}
}

func TestUpFilesInInventory(t *testing.T) {
	h := newFakeHost(t)
	base := baseImage(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	intentFirst(t, &e)
	forUp(t, upPhase{"boot-files", bootFiles})
	if _, err := Up(context.Background(), e, UpOptions{BaseImage: base, VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
}

func TestUpBootFilesRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*testing.T, *fakeHost, *tools) string
		reason string
	}{
		"base image not pinned": {func(t *testing.T, _ *fakeHost, _ *tools) string {
			p := baseImage(t)
			baseImageSHA512 = strings.Repeat("0", 128)
			return p
		}, "not the pinned"},
		"base image unreadable": {func(t *testing.T, _ *fakeHost, _ *tools) string {
			return filepath.Join(t.TempDir(), "missing.qcow2")
		}, "the cached copy in ~/.cache/dra-voip-lab is used"},
		"debugfs writes nothing": {func(t *testing.T, _ *fakeHost, tl *tools) string {
			tl.skip = "vmlinuz"
			return baseImage(t)
		}, "left no"},
		"grub.cfg empty": {func(t *testing.T, _ *fakeHost, tl *tools) string {
			tl.skip = "grub.cfg"
			return baseImage(t)
		}, "left no"},
		"sha256 after install differs": {func(t *testing.T, h *fakeHost, _ *tools) string {
			h.out[sudoKey("sha256sum", "--", testKernel)] = strings.Repeat("a", 64) + "  x\n"
			return baseImage(t)
		}, "after install"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			e := upEnv(h)
			tl := newTools(h)
			e.Exec = tl.exec
			base := tc.change(t, h, tl)
			forUp(t, upPhase{"boot-files", bootFiles})
			_, err := Up(context.Background(), e, UpOptions{BaseImage: base, VMUser: "dravoip"})
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("up: %v, want %s", err, tc.reason)
			}
			if strings.Contains(name, "base image") && slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "sudo" && c[3] == "install" }) {
				t.Error("installed from an unchecked base image")
			}
		})
	}
}

func TestUpBaseImageDownload(t *testing.T) {
	for name, pinned := range map[string]bool{"pinned": true, "other": false} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			baseImage(t)
			if !pinned {
				baseImageSHA512 = strings.Repeat("0", 128)
			}
			h := newFakeHost(t)
			_, _, err := upWith(t, h, UpOptions{VMUser: "dravoip"}, upPhase{"boot-files", bootFiles})
			cached := filepath.Join(home, ".cache", "dra-voip-lab", lab.BaseImageName)
			_, statErr := os.Stat(cached)
			_, tmpErr := os.Stat(cached + ".download")
			if pinned != (err == nil) || pinned != (statErr == nil) || !errors.Is(tmpErr, fs.ErrNotExist) {
				t.Errorf("up %v, cached %v, temporary %v", err, statErr, tmpErr)
			}
			want := "curl -fL --retry 3 --retry-all-errors -sS --connect-timeout 30 --speed-limit 1024 --speed-time 120 -o " +
				filepath.Join(home, ".cache", "dra-voip-lab", lab.BaseImageName+".download") + " " + lab.BaseImageURL
			if !slices.ContainsFunc(h.calls, func(c []string) bool { return strings.Join(c, " ") == want }) {
				t.Error("no download")
			}
		})
	}
}

// A crash can leave the cached base image empty.
func TestUpBaseImageEmptyCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	baseImage(t)
	cached := filepath.Join(home, ".cache", "dra-voip-lab", lab.BaseImageName)
	err := os.MkdirAll(filepath.Dir(cached), 0o700)
	if err == nil {
		err = os.WriteFile(cached, nil, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	old := fsync
	var synced []string
	fsync = func(f *os.File) error { synced = append(synced, f.Name()); return nil }
	t.Cleanup(func() { fsync = old })
	if _, _, err := upWith(t, newFakeHost(t), UpOptions{VMUser: "dravoip"}, upPhase{"boot-files", bootFiles}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(cached); err != nil || string(b) != "base image" {
		t.Errorf("cache holds %q, %v; want the pinned image", b, err)
	}
	if dir := filepath.Dir(cached); !slices.Contains(synced, cached+".download") || !slices.Contains(synced, dir) {
		t.Errorf("synced %q, want %s.download and %s", synced, cached, dir)
	}
}

var bootAndDisks = []upPhase{{"boot-files", bootFiles}, {"disks", disks}}

func TestUpDisks(t *testing.T) {
	h := newFakeHost(t)
	base := baseImage(t)
	e, _, err := upWith(t, h, UpOptions{BaseImage: base, VMUser: "dravoip"}, bootAndDisks...)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(e.StateDir, "builds", testBuild, "work")
	for _, vm := range lab.G0b().VMs {
		w := filepath.Join(work, vm.Name+".qcow2")
		want := []string{
			"qemu-img convert -f qcow2 -O qcow2 " + base + " " + w,
			"qemu-img resize " + w + " " + strconv.Itoa(vm.DiskGiB) + "G",
			sudoKey("install", "-m", "0600", "-o", "root", "-g", "root", w, lab.DiskPath(vm.Name)),
		}
		var got []string
		for _, c := range h.calls {
			if k := strings.Join(c, " "); slices.Contains(want, k) {
				got = append(got, k)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q", vm.Name, got)
		}
		if _, err := os.Stat(w); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left in work: %v", w, err)
		}
		if h.files[lab.DiskPath(vm.Name)].mode != 0o600 {
			t.Errorf("%s mode %v", vm.Name, h.files[lab.DiskPath(vm.Name)].mode)
		}
	}
	for _, c := range h.calls {
		if c[0] == "sudo" && slices.Contains(c, "qemu-img") {
			t.Errorf("qemu-img as root: %q", c)
		}
	}
}

func TestUpDiskMode(t *testing.T) {
	h := newFakeHost(t)
	base := baseImage(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	tl.mode = map[string]fs.FileMode{lab.DiskPath("worker-a"): 0o604}
	e.Exec = tl.exec
	forUp(t, bootAndDisks...)
	_, err := Up(context.Background(), e, UpOptions{BaseImage: base, VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "worker-a.qcow2 is -rw----r-- after install") {
		t.Errorf("up: %v", err)
	}
	if slices.ContainsFunc(h.calls, func(c []string) bool { return slices.Contains(c, lab.DiskPath("worker-b")) }) {
		t.Error("went on after a disk others can read")
	}
}

func TestUpChecksWorkSpace(t *testing.T) {
	for name, shrink := range map[string]func(map[string]fakeMount, Env){
		"state alone, 4 GiB": func(m map[string]fakeMount, e Env) {
			m[e.StateDir] = fakeMount{dev: 9, avail: 4 * gib, inodes: 1e6}
		},
		"image, state and evidence on one, 30 GiB": func(m map[string]fakeMount, e Env) {
			for _, p := range []string{lab.ImageDir, e.StateDir, e.EvidenceDir} {
				m[p] = fakeMount{dev: 9, avail: 30 * gib, inodes: 1e6}
			}
		},
		"state inodes": func(m map[string]fakeMount, e Env) {
			m[e.StateDir] = fakeMount{dev: 9, avail: 100 * gib, inodes: 99}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			base := baseImage(t)
			_, mounts := newHostReads(t, h)
			e := upEnv(h)
			e.Exec = newTools(h).exec
			forUp(t, upPhase{"boot-files", func(ctx context.Context, u *upRun) error {
				shrink(mounts, e)
				return bootFiles(ctx, u)
			}}, upPhase{"disks", disks})
			_, err := Up(context.Background(), e, UpOptions{BaseImage: base, VMUser: "dravoip"})
			if err == nil || !strings.Contains(err.Error(), "precondition/") {
				t.Errorf("up: %v", err)
			}
			if slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "qemu-img" && c[1] == "resize" }) {
				t.Error("made disks without the space")
			}
		})
	}
}
