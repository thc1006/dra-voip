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

package lab

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
)

const recordCommit = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func sampleRecord() BuildRecord {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r := BuildRecord{
		Schema: 1, BuildID: "lab-20261207T100000Z-a1b2", Commit: recordCommit, ObjectFormat: "sha256",
		Describe: "798016d-dirty", Dirty: true, HostRole: HostRole, Start: t0, End: t0.Add(time.Hour),
		KeySHA256: strings.Repeat("a", 64), KeyExpiry: t0.Add(500 * time.Hour),
		Grub:         GrubEntry{Kernel: "/boot/vmlinuz-x", Initrd: "/boot/initrd.img-x", Cmdline: "root=PARTUUID=p ro"},
		Boot:         Boot{Kernel: ImageDir + "/boot/vmlinuz-x", Initrd: ImageDir + "/boot/initrd.img-x", Cmdline: "root=PARTUUID=p ro"},
		KernelSHA256: strings.Repeat("b", 64), InitrdSHA256: strings.Repeat("c", 64),
		VMs: []VMRecord{{Name: "cp", Domain: "dravoip-lab-cp", Clocksource: "kvm-clock", Modules: []string{"overlay"},
			Packages: PackageRecord{InRelease: map[string]string{"pkgs.k8s.io": strings.Repeat("d", 64)},
				Debs:          []Deb{{Name: "kubeadm", Version: "1.37.3-1.1", Arch: "amd64", SHA256: strings.Repeat("e", 64)}},
				KubeadmImages: []ImageRef{{Name: "kube-apiserver", Ref: "registry.k8s.io/kube-apiserver:v1.37.3", Kind: "registry", ConfigDigest: "sha256:" + strings.Repeat("f", 64), RepoDigests: []string{"registry.k8s.io/kube-apiserver@sha256:" + strings.Repeat("1", 64)}, Target: RoleControlPlane}}},
			Secrets: []SecretFile{{Name: "admin.conf", Mode: 0o600, When: "after:cluster"}}}},
		Versions:      DefaultVersions(),
		Checks:        []Check{{Name: "clocksource", OK: true}},
		AppArmorFirst: map[string]string{"libvirt-x": strings.Repeat("2", 64)},
		Networks:      []NetRecord{{Name: MgmtNetwork, UUID: "u", Bridge: MgmtBridge}},
		Images:        []ImageRef{{Name: "relay", Kind: "archive", Archive: "relay.tar", ArchiveSHA256: strings.Repeat("3", 64), Target: RoleWorker}},
		Forwarding:    []ForwardRead{{Phase: "before:prereq", Value: 1}},
		AptHoldSet:    []Deb{{Name: "libvirt-daemon", Version: "11.3.0-3", Arch: "amd64"}},
		Phases:        []Phase{{Name: "prereq", Start: t0, End: t0.Add(time.Minute), Seconds: 60, OK: true}},
		Snapshot:      SnapshotName,
	}
	r.BaseImage.Name, r.BaseImage.SHA512 = BaseImageName, BaseImageSHA512
	r.EtcBaseline.Files, r.EtcBaseline.SHA256 = 3, strings.Repeat("4", 64)
	return r
}

func TestBuildRecordRoundTrip(t *testing.T) {
	want := sampleRecord()
	path := filepath.Join(t.TempDir(), "build.json")
	if err := WriteRecord(path, want); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var got BuildRecord
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", fi.Mode(), err)
	}
}

func TestPhaseNames(t *testing.T) {
	up := []string{"prereq", "boot-files", "disks", "seeds", "networks", "table", "injector", "domains", "first-boot", "cluster", "images", "checks", "snapshot"}
	if got := UpPhases(); !slices.Equal(got, up) {
		t.Errorf("UpPhases() = %q, want %q", got, up)
	}
	if got := RebuildPhases(); !slices.Equal(got, []string{"down", "residue", "m01"}) {
		t.Errorf("RebuildPhases() = %q", got)
	}
	for _, name := range append(up, "down", "residue", "m01") {
		r := sampleRecord()
		r.Phases = []Phase{{Name: name}}
		if err := WriteRecord(filepath.Join(t.TempDir(), "b.json"), r); err != nil {
			t.Errorf("phase %s: %v", name, err)
		}
	}
	r := sampleRecord()
	r.Phases = append(r.Phases, Phase{Name: "kubeadm"})
	path := filepath.Join(t.TempDir(), "b.json")
	if err := WriteRecord(path, r); err == nil || !strings.Contains(err.Error(), "kubeadm") {
		t.Errorf("unknown phase: err = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record written despite the error: %v", err)
	}
}

func TestWriteRecordAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build.json")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := writeRecordData
	writeRecordData = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("disk full")
	}
	t.Cleanup(func() { writeRecordData = old })
	if err := WriteRecord(path, sampleRecord()); err == nil {
		t.Fatal("WriteRecord succeeded on a failed write")
	}
	if b, _ := os.ReadFile(path); string(b) != "old\n" {
		t.Errorf("file is %q after a failed write, want the old one", b)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*")); len(m) != 0 {
		t.Errorf("temporary files left: %q", m)
	}
}

func TestBuildRecordCommitFormat(t *testing.T) {
	for name, mod := range map[string]func(*BuildRecord){
		"short commit":  func(r *BuildRecord) { r.Commit = "798016d" },
		"upper commit":  func(r *BuildRecord) { r.Commit = strings.ToUpper(recordCommit) },
		"sha1 commit":   func(r *BuildRecord) { r.Commit = recordCommit[:40] },
		"object format": func(r *BuildRecord) { r.ObjectFormat = "sha1" },
	} {
		r := sampleRecord()
		mod(&r)
		if err := WriteRecord(filepath.Join(t.TempDir(), "b.json"), r); err == nil {
			t.Errorf("%s: WriteRecord succeeded", name)
		}
	}
	for _, d := range []string{"v0.1.0", "798016d-dirty", ""} {
		r := sampleRecord()
		r.Describe = d
		if err := WriteRecord(filepath.Join(t.TempDir(), "b.json"), &r); err != nil {
			t.Errorf("describe %q: %v", d, err)
		}
	}
}

func TestPhaseErrorIsTheOnlyErrorField(t *testing.T) {
	for _, f := range reflect.VisibleFields(reflect.TypeFor[BuildRecord]()) {
		if strings.Contains(f.Name, "Error") {
			t.Errorf("BuildRecord has field %s; a failure belongs in its Phase", f.Name)
		}
	}
	if _, ok := reflect.TypeFor[Phase]().FieldByName("Error"); !ok {
		t.Error("Phase has no Error field")
	}
}

func sampleHostState() HostState {
	g := &bridgenf.Flags{}
	return HostState{
		At: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC), Phase: "before:prereq", TableCount: 9,
		TablesSHA256: strings.Repeat("5", 64), RulesetSHA256: strings.Repeat("6", 64),
		IPRuleSHA256: strings.Repeat("7", 64), Table52SHA256: strings.Repeat("8", 64),
		Bridge: bridgenf.State{BrNetfilterLoaded: true, Global: g, Bridges: map[string]bridgenf.Flags{MgmtBridge: {}}},
		Kernel: KernelState{Release: "6.12.0", BootID: "b"}, Libvirt: "11.3.0", QEMU: "10.0.13",
		AptHolds: []string{"libvirt-daemon"}, IPv4Forward: 1, MemAvailableKiB: 40 << 20,
		Free: []MountFree{{Roles: []string{"image", "state"}, AvailKiB: 100 << 20, InodesFree: 1 << 20}},
	}
}

func TestHostStateRoundTrip(t *testing.T) {
	want := sampleHostState()
	path := filepath.Join(t.TempDir(), "host.json")
	if err := WriteRecord(path, want); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var got HostState
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
}

func TestRecordHasNoHostIdentity(t *testing.T) {
	var names []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[HostState]()) {
		names = append(names, f.Name)
	}
	want := []string{"At", "Phase", "TableCount", "TablesSHA256", "RulesetSHA256", "IPRuleSHA256", "Table52SHA256",
		"Bridge", "Kernel", "Libvirt", "QEMU", "AptHolds", "IPv4Forward", "MemAvailableKiB", "Free"}
	if !slices.Equal(names, want) {
		t.Errorf("HostState fields %q, want %q: table names stay in host/", names, want)
	}
	r := sampleRecord()
	r.HostStates = []HostState{sampleHostState()}
	path := filepath.Join(t.TempDir(), "build.json")
	if err := WriteRecord(path, r); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["hostRole"] != HostRole {
		t.Errorf("hostRole %v, %v", m["hostRole"], err)
	}
	for _, bad := range []string{"/home/", `"table `} {
		if bytes.Contains(b, []byte(bad)) {
			t.Errorf("record holds %q", bad)
		}
	}
	for name, mod := range map[string]func(*BuildRecord){
		"host name":       func(r *BuildRecord) { r.HostRole = "build-host-1" },
		"image path":      func(r *BuildRecord) { r.BaseImage.Name = "/var/lib/libvirt/images/base/" + BaseImageName },
		"host state when": func(r *BuildRecord) { r.HostStates[0].Phase = "prereq" },
	} {
		r := sampleRecord()
		r.HostStates = []HostState{sampleHostState()}
		mod(&r)
		if err := WriteRecord(filepath.Join(t.TempDir(), "b.json"), r); err == nil {
			t.Errorf("%s: WriteRecord succeeded", name)
		}
	}
}

// TestRecordKeysCamelCase walks every struct a build record holds: each
// field needs a camelCase JSON key, or build.json changes format when one
// is added later.
func TestRecordKeysCamelCase(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			walk(typ.Elem())
			return
		case reflect.Struct:
		default:
			return
		}
		if seen[typ] || typ == reflect.TypeFor[time.Time]() {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			switch {
			case f.Anonymous && name == "":
			case name == "" || name[0] < 'a' || name[0] > 'z':
				t.Errorf("%s.%s has JSON key %q", typ, f.Name, name)
			}
			walk(f.Type)
		}
	}
	walk(reflect.TypeFor[BuildRecord]())
}
