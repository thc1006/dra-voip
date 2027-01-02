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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// wholeLab is a host with the whole lab of testBuild running, current and
// with its base snapshot, and the up fakes. build makes the lab of an
// attempt on it, with cp's images of digest and host keys of its own.
func wholeLab(t *testing.T, digest string) (h *snapHost, e Env, build func(*Attempt, *lab.BuildRecord) error) {
	t.Helper()
	h = newSnapHost(t)
	h.bootable()
	newHostReads(t, h.fakeHost)
	e = h.env()
	fakeClock(&e)
	build = func(a *Attempt, rec *lab.BuildRecord) error {
		h.labDomains(a.StateFile.BuildID)
		h.labNetworks(a.StateFile.BuildID)
		h.labTable = labListing
		h.labFiles()
		h.files[lab.DiskPath("cp")] = fakeFile{mode: 0o600, uid: 64055, gid: 992, blocks: 8}
		for _, r := range labResources(h.fakeHost) {
			if err := errors.Join(a.Intent(Resource{Kind: r.Kind, Name: r.Name}), a.Created(r)); err != nil {
				return err
			}
		}
		rec.VMs = []lab.VMRecord{{Name: "cp", DpkgSHA256: "bbbb", Packages: lab.PackageRecord{KubeadmImages: []lab.ImageRef{
			{Ref: "registry.k8s.io/kube-apiserver:v1.37.3", ConfigDigest: digest, Target: lab.RoleControlPlane}}}}}
		p := filepath.Join(a.dir(), "ssh", "known_hosts")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		return os.WriteFile(p, []byte("keys of "+a.StateFile.BuildID), 0o600)
	}
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	rec := lab.BuildRecord{Schema: 1, BuildID: testBuild, Commit: testCommit, ObjectFormat: "sha256", HostRole: lab.HostRole}
	err = build(a, &rec)
	if err == nil {
		err = lab.WriteRecord(filepath.Join(a.dir(), "build.json"), rec)
	}
	if err == nil {
		err = a.Publish()
	}
	if err != nil {
		t.Fatal(err)
	}
	h.snap(testGen)
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen,
		State: ProgressComplete, VMs: allSteps(VMDone)}
	if err := writeProgress(e.StateDir, p); err != nil {
		t.Fatal(err)
	}
	return h, e, build
}

func TestStartingLab(t *testing.T) {
	_, e, _ := wholeLab(t, "sha256:1111")
	_, n, err := startingLab(t.Context(), e)
	if want := (InventoryCount{Domains: 5, ActiveDomains: 5, Networks: 2, Snapshots: 5, Table: true, ImageBytes: 8 * 512}); err != nil || n != want {
		t.Errorf("counted %+v, %v; want %+v", n, err, want)
	}
	for name, change := range map[string]func(*snapHost, Env){
		"no current": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "current")); err != nil {
				t.Fatal(err)
			}
		},
		"a domain gone":      func(h *snapHost, _ Env) { delete(h.domains, lab.DomainName("ua-2")) },
		"a domain shut off":  func(h *snapHost, _ Env) { h.domains[lab.DomainName("worker-a")].state = "shut off" },
		"a network inactive": func(h *snapHost, _ Env) { h.networks[lab.MediaNetwork].active = false },
		"no table":           func(h *snapHost, _ Env) { h.labTable = "" },
		"no base snapshot":   func(h *snapHost, _ Env) { delete(h.snaps, lab.DomainName("cp")) },
		"no snapshot record": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
		},
		"base snapshots without a record": func(h *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
			for _, snaps := range h.snaps {
				snaps[lab.SnapshotName].desc = ""
			}
		},
		"a revert in progress": func(_ *snapHost, e Env) {
			p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpRevert, Generation: testGen,
				State: ProgressInProgress, VMs: allSteps(VMPending)}
			if err := writeProgress(e.StateDir, p); err != nil {
				t.Fatal(err)
			}
		},
		"a lab domain of another build": func(h *snapHost, _ Env) {
			h.domains[lab.DomainName("cp")].xml = domainXML("cp", otherBuild, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e, _ := wholeLab(t, "sha256:1111")
			change(h, e)
			if _, _, err := startingLab(t.Context(), e); err == nil {
				t.Error("no error; want the lab refused")
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changed the host: %q; want no change", c)
			}
		})
	}
}

// rebuildIDs are the builds up makes on a rebuildHost, in order.
var rebuildIDs = []string{"lab-20261207T100000Z-0001", "lab-20261207T110000Z-0002"}

// rebuildHost is a wholeLab where up makes the lab of the next of
// rebuildIDs in one fake phase, with the base image in the cache and the
// lab tools beside labctl, and undefining a domain drops its snapshots,
// as libvirt does.
func rebuildHost(t *testing.T, digest string) (*snapHost, Env) {
	t.Helper()
	h, e, build := wholeLab(t, digest)
	h.out[virshKey("domcapabilities --virttype kvm --arch x86_64 --machine q35")] = domcaps("yes")
	ids := rebuildIDs
	forUp(t, upPhase{"domains", func(_ context.Context, u *upRun) error {
		u.rec.Images = []lab.ImageRef{{Name: "rtpengine", Kind: "archive", Archive: "rtpengine.tar", ArchiveSHA256: sha256Hex("archive")},
			{Name: "kamailio", Kind: "registry"}}
		return build(u.a, &u.rec)
	}})
	tempHome(t)
	base, err := cacheFile(lab.BaseImageName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, p := range []string{base, filepath.Join(bin, "labctl"), filepath.Join(bin, "resp"), filepath.Join(bin, "probe")} {
		if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := besideLabctl
	besideLabctl = func(name string) (string, error) { return filepath.Join(bin, name), nil }
	t.Cleanup(func() { besideLabctl = old })
	newBuildID = func(time.Time) (string, error) {
		id := ids[0]
		ids = ids[1:]
		return id, nil
	}
	for _, vm := range lab.G0b().Names() {
		u, _ := lab.VMUUID(vm)
		h.before[virshKey("undefine", "--snapshots-metadata", u)] = func() { delete(h.snaps, lab.DomainName(vm)) }
	}
	return h, e
}

// phaseNames returns the names of r's phases joined by commas.
func phaseNames(r RebuildRecord) string {
	var names []string
	for _, p := range r.Phases {
		names = append(names, p.Name)
	}
	return strings.Join(names, ",")
}

func TestRebuildTwice(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2", len(recs))
	}
	whole := InventoryCount{Domains: 5, ActiveDomains: 5, Networks: 2, Snapshots: 5, Table: true, ImageBytes: 8 * 512}
	prev := testBuild
	for i, r := range recs {
		if r.Attempt != i+1 || r.PrevBuildID != prev || r.BuildID != rebuildIDs[i] || r.Commit != testCommit || r.HostRole != lab.HostRole {
			t.Errorf("cycle %d: attempt %d, build %s after %s, commit %s, role %s; want %d, %s after %s, %s, %s",
				i+1, r.Attempt, r.BuildID, r.PrevBuildID, r.Commit, r.HostRole, i+1, rebuildIDs[i], prev, testCommit, lab.HostRole)
		}
		if r.StartInventory != whole {
			t.Errorf("cycle %d: started from %+v, want %+v", i+1, r.StartInventory, whole)
		}
		if got := phaseNames(r); got != "down,residue,prereq,domains,snapshot" {
			t.Errorf("cycle %d: phases %s; want down,residue,prereq,domains,snapshot", i+1, got)
		}
		if !r.OK || r.Counted || len(r.Residue.Violations) != 0 || r.Residue.BuildID != prev {
			t.Errorf("cycle %d: ok %v, counted %v, residue %+v; want ok, not counted without M01, no violations, of %s", i+1, r.OK, r.Counted, r.Residue, prev)
		}
		cp := map[string]string{"registry.k8s.io/kube-apiserver:v1.37.3": "sha256:1111"}
		if !r.KeysDiffer || r.PrevKnownHostsSHA256 != hexSHA256([]byte("keys of "+prev)) || r.KnownHostsSHA256 != hexSHA256([]byte("keys of "+r.BuildID)) ||
			!r.ControlPlaneSame || !maps.Equal(r.ControlPlane, cp) || !maps.Equal(r.PrevControlPlane, cp) || r.PrevBuildSHA256 == "" || r.CompareErrors != nil {
			t.Errorf("cycle %d: keys %v %s to %s, control plane %v %v to %v, previous build.json %q, errors %q; want new keys, the same %v",
				i+1, r.KeysDiffer, r.PrevKnownHostsSHA256, r.KnownHostsSHA256, r.ControlPlaneSame, r.PrevControlPlane, r.ControlPlane, r.PrevBuildSHA256, r.CompareErrors, cp)
		}
		if r.PackagesDiffer != nil {
			t.Errorf("cycle %d: packages differ on %q, want none", i+1, r.PackagesDiffer)
		}
		if r.Seconds != r.End.Sub(r.Start).Seconds() || r.Start.After(r.Phases[0].Start) {
			t.Errorf("cycle %d: %v s from %v to %v; want the span, starting at the first phase", i+1, r.Seconds, r.Start, r.End)
		}
		var got RebuildRecord
		if err := readJSON(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+r.BuildID+".json"), &got); err != nil || got.BuildID != r.BuildID {
			t.Errorf("cycle %d: record of build %s, %v; want %s", i+1, got.BuildID, err, r.BuildID)
		}
		prev = r.BuildID
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != rebuildIDs[1]+"/ready" {
		t.Errorf("current %s; want %s/ready", buildOf(s.Current), rebuildIDs[1])
	}
}

func TestRebuildInputs(t *testing.T) {
	v := lab.DefaultVersions()
	pinned := []string{"debian-packages", "containerd", "runc", "kubeadm", "kubelet", "kubectl", "cri-tools", "kubernetes-cni",
		"kubernetes-key", "control-plane-images", "kamailio", "flannel", "flannel-cni-plugin"}
	for _, c := range []struct {
		name      string
		baseImage bool // given with -base-image
		flannel   bool // in the cache
		refetch   bool // and downloaded again by up
		m01       bool
		host      []string
		downloads []string
	}{
		{"cached base image", false, false, false, true,
			[]string{"base-image", "labctl", "resp", "probe", "g0run", "rtpengine"}, append([]string{"flannel-manifest"}, pinned...)},
		{"base image file and cached manifest", true, true, false, true,
			[]string{"base-image", "flannel-manifest", "labctl", "resp", "probe", "g0run", "rtpengine"}, pinned},
		{"cached manifest downloaded again", true, true, true, true,
			[]string{"base-image", "labctl", "resp", "probe", "g0run", "rtpengine"}, append(slices.Clone(pinned), "flannel-manifest")},
		{"without -m01", false, false, false, false,
			[]string{"base-image", "labctl", "resp", "probe", "rtpengine"}, append([]string{"flannel-manifest"}, pinned...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, e := rebuildHost(t, "sha256:1111")
			f := &fakeM01{t: t, verdict: passing[lab.FinalVerdict], gates: passing[lab.GatesRecord]}
			o := m01Options(t, f, "20261207T100500Z-aaaa")
			o.Times, o.M01 = 1, c.m01
			if c.baseImage {
				o.Up.BaseImage = filepath.Join(t.TempDir(), "base.qcow2")
				if err := os.WriteFile(o.Up.BaseImage, []byte("base.qcow2"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, _ := cacheFile(flannelFile(v))
			if c.flannel {
				if err := os.WriteFile(p, []byte("manifest"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.refetch {
				// A phase of up puts a new file in place, as download does.
				upPhases = append([]upPhase{{"boot-files", func(context.Context, *upRun) error {
					if err := os.WriteFile(p+".download", []byte("manifest"), 0o600); err != nil {
						return err
					}
					return os.Rename(p+".download", p)
				}}}, upPhases...)
			}
			recs, err := Rebuild(t.Context(), e, o)
			if err != nil || len(recs) != 1 {
				t.Fatalf("%d records, %v; want 1", len(recs), err)
			}
			// The evidence copy is the one that must name no host path.
			var r RebuildRecord
			if err := readJSON(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+recs[0].BuildID+".json"), &r); err != nil {
				t.Fatal(err)
			}
			var host, downloads []string
			for _, in := range r.HostInputs {
				host = append(host, in.Name)
				if len(in.SHA256) != 64 || strings.Contains(in.File, "/") {
					t.Errorf("host input %+v; want a file name and its SHA-256", in)
				}
			}
			for _, in := range r.Downloads {
				downloads = append(downloads, in.Name)
			}
			if r.Schema != rebuildSchema || !slices.Equal(host, c.host) || !slices.Equal(downloads, c.downloads) || r.CompareErrors != nil {
				t.Fatalf("schema %d, host inputs %q, downloads %q, errors %q; want %d, %q, %q, none", r.Schema, host, downloads, r.CompareErrors, rebuildSchema, c.host, c.downloads)
			}
			if base := r.HostInputs[0]; c.baseImage && (base.File != "base.qcow2" || base.SHA256 != sha256Hex("base.qcow2")) {
				t.Errorf("base image %+v; want base.qcow2 with its SHA-256", base)
			}
			if d := r.Downloads[0]; !c.flannel && (d.Version != v.Flannel || d.SHA256 != v.FlannelManifestSHA256) {
				t.Errorf("flannel manifest %+v; want %s with SHA-256 %s", d, v.Flannel, v.FlannelManifestSHA256)
			}
			if k := r.Downloads[slices.Index(downloads, "kubernetes-key")]; k.Version != v.K8sKeyFingerprint {
				t.Errorf("kubernetes key %+v; want fingerprint %s", k, v.K8sKeyFingerprint)
			}
			for name, sum := range map[string]string{"cri-tools": v.CRIToolsSHA256, "kubernetes-cni": v.KubernetesCNISHA256} {
				if d := r.Downloads[slices.Index(downloads, name)]; d.SHA256 != sum {
					t.Errorf("%s SHA-256 %s; want %s", name, d.SHA256, sum)
				}
			}
			b, err := os.ReadFile(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+r.BuildID+".json"))
			if err != nil || !strings.Contains(string(b), `"pageCacheDropped": false`) {
				t.Errorf("record %s, %v; want pageCacheDropped false", b, err)
			}
		})
	}
}

// notCounted checks that a rebuild of two cycles stopped after the first,
// which passed but kept the keys or changed the control plane, and left
// its lab in place.
func notCounted(t *testing.T, e Env, recs []RebuildRecord, err error) RebuildRecord {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "lab rebuild 1: the cycle does not count") || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and a cycle that does not count", len(recs), err)
	}
	if !recs[0].OK {
		t.Errorf("ok %v; want ok", recs[0].OK)
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != rebuildIDs[0]+"/ready" {
		t.Errorf("current %s; want the cycle's lab %s left in place", buildOf(s.Current), rebuildIDs[0])
	}
	return recs[0]
}

// otherPrevBuild gives the previous build other packages and another image
// on cp than wholeLab's.
func otherPrevBuild(t *testing.T, e Env) {
	t.Helper()
	rec := lab.BuildRecord{Schema: 1, BuildID: testBuild, Commit: testCommit, ObjectFormat: "sha256", HostRole: lab.HostRole,
		VMs: []lab.VMRecord{{Name: "cp", DpkgSHA256: "aaaa", Packages: lab.PackageRecord{KubeadmImages: []lab.ImageRef{
			{Ref: "registry.k8s.io/kube-apiserver:v1.37.3", ConfigDigest: "sha256:2222", Target: lab.RoleControlPlane}}}}}}
	if err := lab.WriteRecord(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), rec); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildControlPlaneChanged(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	otherPrevBuild(t, e)
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if r := notCounted(t, e, recs, err); r.ControlPlaneSame || r.PrevControlPlane["registry.k8s.io/kube-apiserver:v1.37.3"] != "sha256:2222" {
		t.Errorf("control plane same %v, previous %v; want false, sha256:2222", r.ControlPlaneSame, r.PrevControlPlane)
	}
	if r := recs[0]; !slices.Equal(r.PackagesDiffer, []string{"cp"}) {
		t.Errorf("packages differ on %q, want cp", r.PackagesDiffer)
	}
}

func TestRebuildPrevBuildUnreadable(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	if err := os.WriteFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), []byte(`{"schema": 1, "extra": 2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	r := notCounted(t, e, recs, err)
	if len(r.CompareErrors) != 1 || !strings.HasPrefix(r.CompareErrors[0], "previous build.json: ") || strings.Contains(r.CompareErrors[0], e.StateDir) || r.PrevBuildSHA256 != "" || r.PackagesDiffer != nil {
		t.Errorf("compare errors %q, previous build.json %q, packages differ on %q; want one decode error without the path, and no VM", r.CompareErrors, r.PrevBuildSHA256, r.PackagesDiffer)
	}
}

func TestRebuildKeysKept(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	if err := os.WriteFile(knownHosts(e, testBuild), []byte("keys of "+rebuildIDs[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if r := notCounted(t, e, recs, err); r.KeysDiffer || r.KnownHostsSHA256 != r.PrevKnownHostsSHA256 {
		t.Errorf("keys differ %v, %s to %s; want false, the same", r.KeysDiffer, r.PrevKnownHostsSHA256, r.KnownHostsSHA256)
	}
}

func TestRebuildRequiresLab(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.networks[lab.MediaNetwork].active = false
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "labctl up and labctl snapshot") || len(recs) != 0 {
		t.Errorf("%d records, %v; want none and an error naming labctl up and labctl snapshot", len(recs), err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q; want no change", c)
	}
	if _, err := os.Stat(filepath.Join(e.EvidenceDir, "G0")); err == nil {
		t.Error("wrote a record of no cycle")
	}
}

// TestRebuildRequiresRunningVMs refuses a lab with a VM that libvirt counts
// as active but that is not running.
func TestRebuildRequiresRunningVMs(t *testing.T) {
	for _, state := range []string{"paused", "pmsuspended"} {
		h, e := rebuildHost(t, "sha256:1111")
		h.domains[lab.DomainName("worker-a")].state = state
		recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
		if err == nil || !strings.Contains(err.Error(), lab.DomainName("worker-a")+" is "+state) || len(recs) != 0 {
			t.Errorf("%s: %d records, %v; want none and an error naming the domain", state, len(recs), err)
		}
		if c := h.changing(); len(c) != 0 {
			t.Errorf("%s: changed the host: %q; want no change", state, c)
		}
	}
}

// domcaps is virsh domcapabilities, cut to what checkQEMUGenID reads.
func domcaps(genid string) string {
	return "<domainCapabilities>\n  <machine>pc-q35-10.0</machine>\n  <features>\n    <vmcoreinfo supported='yes'/>\n" +
		"    <genid supported='" + genid + "'/>\n  </features>\n</domainCapabilities>\n"
}

// TestRebuildNoQEMUGenID leaves the lab up when the host could not give
// the new one a <genid>.
func TestRebuildNoQEMUGenID(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.out[virshKey("domcapabilities --virttype kvm --arch x86_64 --machine q35")] = domcaps("no")
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "<genid>") || len(recs) != 0 || len(h.changing()) != 0 {
		t.Errorf("%d records, %v, changes %q; want none and an error naming <genid>", len(recs), err, h.changing())
	}
}

// TestRebuildUnfitHost leaves the lab up on a host up would refuse.
func TestRebuildUnfitHost(t *testing.T) {
	for version, want := range map[string]string{
		strings.ReplaceAll(virshVersion, "libvirt 11.3.0", "libvirt 12.9.0"): "precondition/libvirt: libvirt 12.9.0",
		"": "virsh version printed no libvirt and QEMU version",
	} {
		h, e := rebuildHost(t, "sha256:1111")
		h.out[virshKey("version")] = version
		recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
		if err == nil || !strings.Contains(err.Error(), want) || len(recs) != 0 || len(h.changing()) != 0 {
			t.Errorf("virsh version %q: %d records, %v, changes %q; want none and %q", version, len(recs), err, h.changing(), want)
		}
	}
}

func TestRebuildTHPDefrag(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	setFile(hostRoot.(fstest.MapFS), "sys/kernel/mm/transparent_hugepage/defrag", "always defer defer+madvise [madvise] never\n")
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "precondition/thp-defrag") || len(recs) != 0 || len(h.changing()) != 0 {
		t.Errorf("%d records, %v, changes %q; want none and precondition/thp-defrag", len(recs), err, h.changing())
	}
}

// TestRebuildHostChangesBetweenCycles leaves up the lab of cycle 1 when
// libvirt changed during it.
func TestRebuildHostChangesBetweenCycles(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	next := newBuildID
	newBuildID = func(now time.Time) (string, error) {
		h.out[virshKey("version")] = strings.ReplaceAll(virshVersion, "libvirt 11.3.0", "libvirt 12.9.0")
		return next(now)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "lab rebuild 2: precondition/libvirt") || len(recs) != 1 || len(h.domains) != 5 {
		t.Errorf("%d records, %v, %d domains; want 1, a refused cycle 2 and 5", len(recs), err, len(h.domains))
	}
}

// TestRebuildSpaceOfOldLab rebuilds on a host that has the memory for a
// lab only once the old one is down.
func TestRebuildSpaceOfOldLab(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	root := hostRoot.(fstest.MapFS)
	roomy := string(root["proc/meminfo"].Data)
	setFile(root, "proc/meminfo", "MemAvailable:   1048576 kB\n")
	h.before[sudoKey("iptables-save")] = func() { setFile(root, "proc/meminfo", roomy) }
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 1})
	if err != nil || len(recs) != 1 {
		t.Errorf("%d records, %v; want 1", len(recs), err)
	}
}

func TestRebuildCanceled(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	recs, err := Rebuild(ctx, e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "labctl up") || len(recs) != 0 || len(h.changing()) != 0 {
		t.Errorf("%d records, %v, changes %q; want none and only the cancellation", len(recs), err, h.changing())
	}
}

func TestRebuildResidueBlocks(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n"
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and an error", len(recs), err)
	}
	r := recs[0]
	if phase, _ := r.Failure(); phase != "residue" || r.OK || phaseNames(r) != "down,residue" || len(r.Residue.Violations) == 0 {
		t.Errorf("failure at %s, ok %v, phases %s, violations %q; want residue, not ok, down,residue, violations", phase, r.OK, phaseNames(r), r.Residue.Violations)
	}
	if r.HostInputs != nil || r.Downloads != nil {
		t.Errorf("inputs %+v, downloads %+v of a cycle that built nothing; want none", r.HostInputs, r.Downloads)
	}
	b, err := os.ReadFile(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-after-"+testBuild+"-"+r.Start.Format("20060102T150405Z")+".json"))
	if err != nil || strings.Contains(string(b), e.EvidenceDir) || !json.Valid(b) || !strings.Contains(string(b), `"error": "residue/violations"`) {
		t.Errorf("record %s, %v; want JSON with the reason code and without the evidence directory", b, err)
	}
}

func TestWriteRebuildKeepsRecords(t *testing.T) {
	e := Env{StateDir: t.TempDir(), EvidenceDir: t.TempDir()}
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for i := range 2 {
		r := RebuildRecord{Schema: rebuildSchema, Attempt: i + 1, PrevBuildID: testBuild, Start: start.Add(time.Duration(i) * time.Minute)}
		if err := writeRebuild(e, r); err != nil {
			t.Fatalf("failure %d before up: %v", i+1, err)
		}
	}
	for _, d := range []string{filepath.Join(e.StateDir, "rebuilds"), filepath.Join(e.EvidenceDir, "G0", "lab-build")} {
		var attempts []int
		files, _ := filepath.Glob(filepath.Join(d, "rebuild-after-*.json"))
		for _, p := range files {
			var r RebuildRecord
			if err := readJSON(p, &r); err != nil {
				t.Fatal(err)
			}
			attempts = append(attempts, r.Attempt)
		}
		if !slices.Equal(attempts, []int{1, 2}) {
			t.Errorf("%s holds the records of attempts %v; want [1 2]", d, attempts)
		}
	}
	err := writeRebuild(e, RebuildRecord{Schema: rebuildSchema, Attempt: 3, PrevBuildID: testBuild, Start: start})
	if err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("a third record at the first one's start: %v; want it refused", err)
	}
}

func TestRebuildStopsOnFailure(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.fail[virshKey("snapshot-create-as", "--domain", "dravoip-lab-worker-b", "--name", lab.SnapshotName, "--description", rebuildIDs[0]+"/1", "--atomic")] = errExit
	otherPrevBuild(t, e)
	f := &fakeM01{t: t, verdict: passing[lab.FinalVerdict], gates: passing[lab.GatesRecord]}
	recs, err := Rebuild(t.Context(), e, m01Options(t, f, "20261207T100500Z-aaaa"))
	if err == nil || !strings.Contains(err.Error(), "lab rebuild 1: snapshot: ") || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and a failed snapshot", len(recs), err)
	}
	phase, reason := recs[0].Failure()
	if phase != "snapshot" || !strings.Contains(reason, "failed") || recs[0].OK || recs[0].BuildID != rebuildIDs[0] || recs[0].M01 != nil || len(f.argvs) != 0 {
		t.Errorf("failure %s: %s, ok %v, build %s, m01 %+v, %d runs; want snapshot, not ok, %s, no run", phase, reason, recs[0].OK, recs[0].BuildID, recs[0].M01, len(f.argvs), rebuildIDs[0])
	}
	if recs[0].PackagesDiffer != nil {
		t.Errorf("packages differ on %q after a failed up, want none", recs[0].PackagesDiffer)
	}
	var names []string
	for _, in := range recs[0].HostInputs {
		names = append(names, in.Name)
	}
	if want := []string{"base-image", "labctl", "resp", "probe", "g0run", "rtpengine"}; !slices.Equal(names, want) {
		t.Errorf("host inputs %q of a failed build; want %q", names, want)
	}
	if s := load(t, e.StateDir); buildOf(s.Pending) != rebuildIDs[0]+"/failed" {
		t.Errorf("pending %s; want %s/failed left in place", buildOf(s.Pending), rebuildIDs[0])
	}
}

func TestRebuildUpFailsBetweenPhases(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	newBuildID = func(time.Time) (string, error) { return "", errors.New("no random bytes") }
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and an error", len(recs), err)
	}
	if phase, reason := recs[0].Failure(); phase != "prereq" || !strings.Contains(reason, "no random bytes") || phaseNames(recs[0]) != "down,residue,prereq" {
		t.Errorf("failure %s: %s, phases %s; want prereq with the error, down,residue,prereq", phase, reason, phaseNames(recs[0]))
	}
	if len(recs[0].HostInputs) == 0 || len(recs[0].Downloads) == 0 {
		t.Errorf("inputs %+v, downloads %+v; want those of a cycle that reached up", recs[0].HostInputs, recs[0].Downloads)
	}
}

// fakeG0run writes a script that records its pid in dir/pid when ready
// and runs trap on SIGINT, then waits; it returns the script and a
// function that waits for the pid.
func fakeG0run(t *testing.T, trap string) (string, func() int) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "g0run")
	script := "#!/bin/sh\ntrap '" + trap + "' INT\necho $$ > " + dir + "/pid.tmp && mv " + dir + "/pid.tmp " + dir + "/pid\n" +
		"while :; do sleep 0.05; done\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p, func() int {
		for range 500 {
			if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
				pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
				if err != nil {
					t.Fatal(err)
				}
				return pid
			}
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
		}
		t.Fatal("the fake g0run never started")
		return 0
	}
}

func TestRunG0runInterrupts(t *testing.T) {
	ints := filepath.Join(t.TempDir(), "ints")
	p, pid := fakeG0run(t, "echo int >> "+ints+"; sleep 1; exit 7")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		child := pid()
		if g, err := syscall.Getpgid(child); err != nil || g != child {
			t.Errorf("process group %d of pid %d, %v: not its own", g, child, err)
		}
		cancel()
	}()
	start := time.Now()
	code, err := runG0run(ctx, []string{p}, nil)
	if err != nil || code != 7 || time.Since(start) < time.Second {
		t.Errorf("exit %d after %v, %v; want 7 after its teardown", code, time.Since(start), err)
	}
	if b, _ := os.ReadFile(ints); string(b) != "int\n" {
		t.Errorf("SIGINTs %q, want one", b)
	}
}

func TestRunG0runLeavesOrphan(t *testing.T) {
	old := g0runGrace
	g0runGrace = 200 * time.Millisecond
	t.Cleanup(func() { g0runGrace, leftRunning.procs = old, nil })
	p, pid := fakeG0run(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	var child int
	go func() {
		child = pid()
		cancel()
	}()
	code, err := runG0run(ctx, []string{p}, nil)
	t.Cleanup(func() {
		// 0 is the test's own process group, if g0run never started.
		if child > 1 {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
	if err == nil || code != -1 || !strings.Contains(err.Error(), "pid "+strconv.Itoa(child)) {
		t.Errorf("exit %d, %v; want -1 and an error naming pid %d", code, err, child)
	}
	if err := syscall.Kill(child, 0); err != nil {
		t.Errorf("the child was killed: %v; want it left running", err)
	}
	ticks, _ := startTicks(child)
	if want := []JobProc{{PID: child, StartTicks: ticks}}; !slices.Equal(leftRunning.procs, want) {
		t.Errorf("left running %+v; want %+v", leftRunning.procs, want)
	}
}

func TestRunG0runNotStarted(t *testing.T) {
	code, err := runG0run(t.Context(), []string{filepath.Join(t.TempDir(), "g0run")}, nil)
	if err == nil || code != -1 {
		t.Errorf("exit %d, %v; want -1 and an error", code, err)
	}
}

// fakeM01 is g0run lab m01 for Rebuild: it writes a passing verdict,
// gate record and run.json of its run on the current build, edited by
// verdict, gates and runJSON; a nil edit leaves the file out, and a nil
// runJSON keeps it passing. It exits code, or fails with err.
type fakeM01 struct {
	t       *testing.T
	code    int
	err     error
	verdict func(*lab.FinalVerdict) any
	gates   func(*lab.GatesRecord) any
	runJSON func(*runjson.Run) any
	argvs   [][]string
	extra   [][]*os.File
}

func (f *fakeM01) run(_ context.Context, argv []string, extra []*os.File) (int, error) {
	f.argvs, f.extra = append(f.argvs, argv), append(f.extra, extra)
	arg := func(name string) string { return argv[slices.Index(argv, name)+1] }
	s, err := LoadState(arg("-state"))
	if err != nil {
		f.t.Fatal(err)
	}
	build, run, dir := s.Current.StateFile.BuildID, arg("-run-id"), arg("-out")
	v := lab.FinalVerdict{Schema: lab.VerdictSchema, BuildID: build, RunID: run, OK: true}
	for _, p := range lab.VerdictParts {
		v.Parts = append(v.Parts, lab.VerdictPart{Name: p, OK: true})
	}
	g := lab.GatesRecord{Schema: lab.GatesSchema, BuildID: build, RunID: run, Names: lab.GateNames, VMs: []string{"ua-1", "ua-2"},
		ConvergenceSeconds: map[string]float64{"ua-1": 0.15, "ua-2": 0.14}, ConvergenceWallSeconds: 0.2}
	for _, name := range lab.GateNames {
		g.Gates = append(g.Gates, lab.GateOutcome{Name: name, Ran: true, OK: true})
	}
	rj := labRunJSON(f.t, run)
	edit := f.runJSON
	if edit == nil {
		edit = passing[runjson.Run]
	}
	if err := os.MkdirAll(filepath.Join(dir, "lab"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	for name, rec := range map[string]any{"lab/verdict.json": f.verdict(&v), "lab/gates.json": f.gates(&g), "run.json": edit(&rj)} {
		p := filepath.Join(dir, name)
		switch rec := rec.(type) {
		case nil:
			continue
		case string:
			err = os.WriteFile(p, []byte(rec), 0o600)
		case runjson.Run:
			var b bytes.Buffer
			if err = rec.Encode(&b); err == nil {
				err = os.WriteFile(p, b.Bytes(), 0o600)
			}
		default:
			err = lab.WriteRecord(p, rec)
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
	return f.code, f.err
}

func passing[T any](r *T) any { return *r }

// labRunJSON is a valid run.json of an M01 run on the lab, of run id and
// a lab built from testCommit.
func labRunJSON(t *testing.T, id string) runjson.Run {
	t.Helper()
	f, err := os.Open("../runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	// Its rerun is of a run after the test's.
	r.RunID, r.Commits.Lab, r.Reruns = runjson.RunID(id), testCommit, nil
	return r
}

// m01Options are rebuild options with an M01, and make f run it under the
// run IDs ids in turn until the test ends.
func m01Options(t *testing.T, f *fakeM01, ids ...string) RebuildOptions {
	lock, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	g0run := filepath.Join(t.TempDir(), "g0run")
	if err := os.WriteFile(g0run, []byte("g0run"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldID, oldRun := m01RunID, m01G0run
	m01RunID = func() string {
		id := ids[0]
		ids = ids[1:]
		return id
	}
	m01G0run = f.run
	t.Cleanup(func() { m01RunID, m01G0run = oldID, oldRun })
	return RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2, M01: true, G0run: g0run,
		Duration: 20 * time.Second, Lock: lock}
}

func TestRebuildM01(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	f := &fakeM01{t: t, verdict: passing[lab.FinalVerdict], gates: passing[lab.GatesRecord]}
	var destroyed []int
	o := m01Options(t, f, "20261207T100500Z-aaaa", "20261207T110500Z-bbbb")
	m01G0run = func(ctx context.Context, argv []string, extra []*os.File) (int, error) {
		destroyed = append(destroyed, len(h.virshCalls("destroy")))
		return f.run(ctx, argv, extra)
	}
	recs, err := Rebuild(t.Context(), e, o)
	if err != nil || len(recs) != 2 {
		t.Fatalf("%d records, %v; want 2", len(recs), err)
	}
	// The second down starts after the first run.
	if !slices.Equal(destroyed, []int{5, 10}) {
		t.Errorf("domains destroyed before each run: %v; want [5 10]", destroyed)
	}
	for i, r := range recs {
		id := []string{"20261207T100500Z-aaaa", "20261207T110500Z-bbbb"}[i]
		dir := filepath.Join(e.EvidenceDir, "G0", id)
		want := []string{o.G0run, "lab", "m01", "-state", e.StateDir, "-out", dir, "-run-id", id, "-duration", "20s", "-lock-fd", "3"}
		if !slices.Equal(f.argvs[i], want) || len(f.extra[i]) != 1 || f.extra[i][0] != o.Lock {
			t.Errorf("cycle %d ran %q with %v; want %q with the lock", i+1, f.argvs[i], f.extra[i], want)
		}
		verdict, _ := os.ReadFile(filepath.Join(dir, "lab", "verdict.json"))
		gates, _ := os.ReadFile(filepath.Join(dir, "lab", "gates.json"))
		runJSON, _ := os.ReadFile(filepath.Join(dir, "run.json"))
		m := r.M01
		if m == nil || m.RunID != id || m.Dir != filepath.Join("G0", id) || m.ExitStatus != 0 || !m.SmokeOK ||
			m.VerdictSHA256 != hexSHA256(verdict) || m.GatesSHA256 != hexSHA256(gates) || m.RunJSONSHA256 != hexSHA256(runJSON) || m.ConvergenceSeconds != 0.2 {
			t.Errorf("cycle %d: m01 %+v; want run %s in G0/%s, exit 0, counted, the files' hashes, 0.2 s", i+1, m, id, id)
		}
		if phaseNames(r) != "down,residue,prereq,domains,snapshot,m01" || !r.OK || !r.Counted {
			t.Errorf("cycle %d: phases %s, ok %v, counted %v; want down to m01, ok, counted", i+1, phaseNames(r), r.OK, r.Counted)
		}
	}
}

func TestRebuildM01RunIDForm(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	f := &fakeM01{t: t, verdict: passing[lab.FinalVerdict], gates: passing[lab.GatesRecord]}
	recs, err := Rebuild(t.Context(), e, m01Options(t, f, "../20261207T100500Z-aaaa"))
	if err == nil || len(recs) != 1 || len(f.argvs) != 0 {
		t.Fatalf("%d records, %d runs, %v; want 1, no run, an error", len(recs), len(f.argvs), err)
	}
	if phase, reason := recs[0].Failure(); phase != "m01" || !strings.Contains(reason, "not of the form") {
		t.Errorf("failure %s: %s; want m01 with the run ID form", phase, reason)
	}
}

func TestRebuildFinalCriterion(t *testing.T) {
	other := func(r *string) { *r = "20261207T090000Z-0000" }
	failPart := func(part, why string) func(*lab.FinalVerdict) any {
		return func(v *lab.FinalVerdict) any {
			v.OK = false
			v.Parts[slices.Index(lab.VerdictParts, part)] = lab.VerdictPart{Name: part, Reasons: []string{why}}
			return *v
		}
	}
	for name, c := range map[string]struct {
		code    int
		err     error
		verdict func(*lab.FinalVerdict) any
		gates   func(*lab.GatesRecord) any
		runJSON func(*runjson.Run) any
	}{
		"g0run exits 1":         {code: 1},
		"g0run left running":    {code: -1, err: errors.New("g0run (pid 42, start 7) did not exit")},
		"verdict does not hold": {verdict: failPart("smoke", "link-stats: no frames")},
		"no verdict":            {verdict: func(*lab.FinalVerdict) any { return nil }},
		"empty verdict":         {verdict: func(*lab.FinalVerdict) any { return "" }},
		"verdict {}":            {verdict: func(*lab.FinalVerdict) any { return "{}" }},
		"verdict of a past run": {verdict: func(v *lab.FinalVerdict) any { other(&v.RunID); return *v }},
		"verdict of another build": {verdict: func(v *lab.FinalVerdict) any {
			v.BuildID = testBuild
			return *v
		}},
		"no gates":            {gates: func(*lab.GatesRecord) any { return nil }},
		"gates {}":            {gates: func(*lab.GatesRecord) any { return "{}" }},
		"gates of a past run": {gates: func(g *lab.GatesRecord) any { other(&g.RunID); return *g }},
		"a gate failed": {gates: func(g *lab.GatesRecord) any {
			g.Gates[0] = lab.GateOutcome{Name: "lab-build", Ran: true, Reason: "precondition/lab-build: stale"}
			return *g
		}},
		"a gate not run": {gates: func(g *lab.GatesRecord) any {
			g.Gates[slices.Index(lab.GateNames, lab.ConvergenceGate)] = lab.GateOutcome{Name: lab.ConvergenceGate}
			return *g
		}},
		"only some gates": {gates: func(g *lab.GatesRecord) any {
			g.Names, g.Gates = g.Names[:1], g.Gates[:1]
			return *g
		}},
		"no clock VMs": {gates: func(g *lab.GatesRecord) any {
			g.VMs = nil
			return *g
		}},
		"no run.json": {runJSON: func(*runjson.Run) any { return nil }},
		"run.json {}": {runJSON: func(*runjson.Run) any { return "{}" }},
		"run.json of a past run": {runJSON: func(r *runjson.Run) any {
			r.RunID = "20261207T090000Z-0000"
			return *r
		}},
		"run.json of another lab": {runJSON: func(r *runjson.Run) any {
			r.Commits.Lab = runjson.Commit(strings.Repeat("f", 64))
			return *r
		}},
		// Runs that only show as invalid after they end: g0run exits 1
		// with the part that failed.
		"bridge netfilter changed": {code: 1, verdict: failPart("post-run", "bridge-nf-call-iptables changed")},
		"kernel taint grew":        {code: 1, verdict: failPart("post-run", "kernel taint gained bits")},
		"boot ID changed":          {code: 1, verdict: failPart("post-run", "boot ID of ua-1 changed")},
		"domain paused":            {code: 1, verdict: failPart("monitors", "domain event Suspended")},
		"a monitor incomplete":     {code: 1, verdict: failPart("monitors", "ua-2 monitor has no end mark")},
		"probe ends early":         {code: 1, verdict: failPart("clock", "probe does not cover the last reading")},
		"teardown failed":          {code: 1, verdict: failPart("cleanup", "relay pod left")},
		"evidence not written":     {code: 1, verdict: failPart("evidence", "pcap not written")},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := rebuildHost(t, "sha256:1111")
			f := &fakeM01{t: t, code: c.code, err: c.err, verdict: c.verdict, gates: c.gates, runJSON: c.runJSON}
			if f.verdict == nil {
				f.verdict = passing[lab.FinalVerdict]
			}
			if f.gates == nil {
				f.gates = passing[lab.GatesRecord]
			}
			recs, err := Rebuild(t.Context(), e, m01Options(t, f, "20261207T100500Z-aaaa", "20261207T110500Z-bbbb"))
			if err == nil || len(recs) != 1 || len(f.argvs) != 1 {
				t.Fatalf("%d records, %d runs, %v; want 1, 1 and an error", len(recs), len(f.argvs), err)
			}
			r := recs[0]
			if phase, _ := r.Failure(); phase != "m01" || r.OK || r.Counted || r.M01 == nil || r.M01.SmokeOK || r.M01.ExitStatus != c.code {
				t.Errorf("failure at %s, ok %v, counted %v, m01 %+v; want m01, not ok, exit status %d", phase, r.OK, r.Counted, r.M01, c.code)
			}
			var got RebuildRecord
			if err := readJSON(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+r.BuildID+".json"), &got); err != nil || got.M01 == nil || got.M01.SmokeOK {
				t.Errorf("written record with m01 %+v, %v; want one that did not count", got.M01, err)
			}
		})
	}
}

func TestRebuildRecordPublic(t *testing.T) {
	for _, c := range []string{"passing", "residue", "prereq"} {
		h, e := rebuildHost(t, "sha256:1111")
		h.tables = append(h.tables, "table inet private_firewall")
		h.qemu["private-vm.xml"] = "f <domain/>"
		switch c {
		case "residue":
			h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n"
		case "prereq":
			// Another domain whose dumpxml fails once down has checked it.
			h.domains["private-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true,
				xml: "<domain type='kvm'>\n  <name>private-vm</name>\n</domain>\n"}
			h.before[sudoKey("iptables-save")] = func() {
				h.fail[virshKey("dumpxml", "private-vm")] = &lab.ExitError{Code: 1, Stderr: "error: private-detail"}
			}
		}
		recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
		if (err != nil) != (c != "passing") || len(recs) == 0 {
			t.Fatalf("%s: %d records, %v; want records, an error only for a failing cycle", c, len(recs), err)
		}
		// The full residue and record, which stay in the state directory,
		// name them.
		if full, _ := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "residue-full.json")); !strings.Contains(string(full), "private-vm") {
			t.Errorf("%s: the residue does not name the test's files: %s", c, full)
		}
		if c == "prereq" {
			full, _ := os.ReadFile(filepath.Join(e.StateDir, "rebuilds", "rebuild-after-"+testBuild+"-"+recs[0].Start.Format("20060102T150405Z")+".json"))
			if !strings.Contains(string(full), "private-detail") {
				t.Errorf("prereq: the state directory's record lost the error: %s", full)
			}
			if phase, reason := recs[0].Failure(); phase != "prereq" {
				t.Errorf("prereq: failure at %s: %s; want prereq", phase, reason)
			}
		}
		files, _ := filepath.Glob(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-*.json"))
		if len(files) != len(recs) {
			t.Errorf("%s: records %q; want %d", c, files, len(recs))
		}
		for _, p := range files {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"private_firewall", "private-vm", "private-detail", e.StateDir, e.EvidenceDir} {
				if strings.Contains(string(b), name) {
					t.Errorf("%s: %s names %s", c, filepath.Base(p), name)
				}
			}
			if c == "prereq" && !strings.Contains(string(b), `"error": "precondition/not-clean"`) {
				t.Errorf("prereq: %s has no reason code: %s", filepath.Base(p), b)
			}
		}
	}
}
