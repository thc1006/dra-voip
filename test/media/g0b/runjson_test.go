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

package g0b

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var evidenceCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

// evidenceRun is a measured run in a directory with the files it wrote,
// on a healthy build.
func evidenceRun(t *testing.T) (Session, Deps, RunContext) {
	t.Helper()
	host := hostFiles()
	host["proc/cpuinfo"] = &fstest.MapFile{Data: []byte("processor\t: 0\nmodel name\t: AMD EPYC 7763 64-Core Processor\n")}
	useHost(t, host)
	sets, err := MachineSets(lab.G0b(), topology.G0b(), evidenceCall, nil)
	if err != nil {
		t.Fatal(err)
	}
	rc := RunContext{RunID: "20261207T120000Z-ab12", Dir: t.TempDir(), Sets: sets}
	b := testBuild()
	b.Commit = strings.Repeat("c", 64)
	b.Versions = lab.DefaultVersions()
	b.Images = []lab.ImageRef{
		{Name: "pjsua", Ref: g0a.PjsuaImage, ConfigDigest: "sha256:" + strings.Repeat("1", 64)},
		{Name: "rtpengine", Ref: g0a.RTPengineImage, ConfigDigest: "sha256:" + strings.Repeat("2", 64)},
		{Name: "kamailio", Ref: kamailiocfg.Image, ConfigDigest: "sha256:" + strings.Repeat("4", 64),
			RepoDigests: []string{"ghcr.io/kamailio/kamailio-ci@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"}},
	}
	d := Deps{Lab: lab.G0b(), Topology: topology.G0b(), StateDir: t.TempDir(), Build: b,
		Commits: runjson.Commits{Test: runjson.Commit(strings.Repeat("d", 64)), Analyzer: runjson.Commit(strings.Repeat("d", 64))}}
	start := time.Date(2026, 12, 7, 12, 0, 5, 0, time.UTC)
	s := Session{RunID: rc.RunID, Dir: rc.Dir, BuildID: b.BuildID, Start: start, End: start.Add(90 * time.Second), Measured: true}
	s.Gates.Host = HostFacts{Kernel: lab.KernelState{Release: "6.12.88+deb13-amd64", BootID: "host-boot"}, Libvirt: "11.3.0", QEMU: "10.0.13"}
	s.Gates.VMs = map[string]VMFacts{}
	for _, vm := range b.VMs {
		s.Gates.VMs[vm.Name] = VMFacts{Boot: vm.Boot, Kernel: lab.KernelState{Release: vm.Boot.Release, BootID: vm.Name + "-boot"},
			Clocksource: "kvm-clock"}
	}
	s.After.Host, s.After.VMs = s.Gates.Host, s.Gates.VMs
	for _, f := range evidenceFiles(rc, evidenceCall, false) {
		writeFile(t, filepath.Join(rc.Dir, f.path), f.id+"\n")
	}
	writeFile(t, filepath.Join(rc.Dir, "kamailio/g0.cfg"), string(kamailio.G0))
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		writeFile(t, filepath.Join(rc.Dir, kamailioReadFile(at)), string(kamailio.G0)+"kamailio-sets\nkamailio-variant\n")
	}
	writeFile(t, filepath.Join(rc.Dir, g0a.KamailioCheckLog), "config file ok, exiting...\n")
	writeFile(t, filepath.Join(d.StateDir, "builds", b.BuildID, "build.json"), "{}\n")
	writeFile(t, filepath.Join(hostRunDir(d, rc), "before", "ip-rule.txt"), "0:\tfrom all lookup local\n")
	s.Gates.Host.BridgeAt, s.After.Host.BridgeAt = start.Add(time.Second), s.End.Add(-time.Second)
	return s, d, rc
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceBuild(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.Gates.Host.BareMetal = true
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if r.Environment != "g0b" || r.RunID != runjson.RunID(rc.RunID) || !r.Start.Equal(s.Start) || !r.End.Equal(s.End) {
		t.Errorf("identity: %s %s %v %v", r.Environment, r.RunID, r.Start, r.End)
	}
	if r.Commits.Lab != runjson.Commit(d.Build.Commit) || r.Commits.Test != d.Commits.Test {
		t.Errorf("commits: %+v", r.Commits)
	}
	b := r.Build
	if p := b.Platform; p == nil || *p != (runjson.Platform{Libvirt: "11.3.0", QEMU: "10.0.13", CPUModel: "AMD EPYC 7763 64-Core Processor", BareMetal: true}) {
		t.Errorf("platform: %+v", p)
	}
	if k := b.Kubernetes; k == nil || k.Version != "v1.38.0" || k.Containerd != "2.3.9" || k.CNIPlugins != "1.9.1" ||
		k.Flannel != "v0.28.11" {
		t.Errorf("kubernetes: %+v", k)
	}
	var hosts []string
	for _, k := range b.Kernels {
		hosts = append(hosts, string(k.Host))
		if k.Host != lab.HostRole && (k.Boot == nil || k.Boot.Record != "boot-before" || k.Boot.KernelPath != testKernel) {
			t.Errorf("kernel of %s: %+v", k.Host, k.Boot)
		}
	}
	if want := append([]string{lab.HostRole}, lab.G0b().Names()...); !slices.Equal(hosts, want) {
		t.Errorf("kernels are for %v, want %v", hosts, want)
	}
}

// tarOf is a tar of files, by name.
func tarOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pjsuaArchive writes a docker archive of an image of ours with labels,
// two layers of build inputs and wrapper, if not empty, as pjsua's wrapper
// as the copy d's build keeps, and returns its config digest.
func pjsuaArchive(t *testing.T, d Deps, labels map[string]string, wrapper string) string {
	t.Helper()
	config, err := json.Marshal(map[string]any{"config": map[string]any{"Labels": labels}})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha(config)
	old := tarOf(t, map[string][]byte{inputsPrefix + "sbom.txt": []byte("old\n"), "usr/bin/pjsua": []byte("elf")})
	files := map[string][]byte{inputsPrefix + "sbom.txt": []byte("libpj 2.18\n"), inputsPrefix + "configure-args.txt": nil,
		inputsPrefix + "conf-backend.txt": []byte("PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND\n"), inputsPrefix + "config-site.sha256": []byte(strings.Repeat("7", 64) + "  config_site.h\n")}
	if wrapper != "" {
		files["./usr/local/bin/pjsua-wrapper"] = []byte(wrapper)
	}
	top := tarOf(t, files)
	manifest := `[{"Config":"` + digest + `.json","Layers":["old.tar","top.tar"]}]`
	writeFile(t, buildFile(d, "images/pjsua.tar"), string(tarOf(t, map[string][]byte{
		"manifest.json": []byte(manifest), digest + ".json": config, "old.tar": old, "top.tar": top})))
	return "sha256:" + digest
}

func TestEvidenceImages(t *testing.T) {
	s, d, rc := evidenceRun(t)
	labels := map[string]string{"dra-voip.base": "docker.io/library/debian:trixie-slim@sha256:" + strings.Repeat("8", 64),
		"dra-voip.apt-snapshot.debian": "20261130T210532Z", "dra-voip.apt-snapshot.debian-security": "20261130T220659Z",
		"dra-voip.upstream.version": "2.18-9-g1ddb4e0f", "dra-voip.upstream.commit": "1ddb4e0f07f168ee7a943a2d9b7f9a59bd35d77a"}
	pj := &d.Build.Images[0]
	pj.Kind, pj.Archive, pj.ConfigDigest = "archive", "pjsua.tar", pjsuaArchive(t, d, labels, "")
	writeFile(t, filepath.Join(d.StateDir, "images", "pjsua.tar"), "staged after the build")
	if err := copyBuildInputs(d, rc.Dir); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "images/pjsua/sbom.txt")); err != nil || string(b) != "libpj 2.18\n" {
		t.Errorf("sbom of the top layer: %q, %v", b, err)
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]runjson.Image{}
	for _, im := range r.Build.Images {
		ids[im.Name] = im
	}
	if k := ids["kamailio"]; k.ID != "sha256:"+runjson.ImageID(strings.Repeat("4", 64)) ||
		k.RepoDigest != runjson.PinnedRef(d.Build.Images[2].RepoDigests[0]) || k.Upstream.Version != "6.1.6" {
		t.Errorf("kamailio image: %+v", k)
	}
	if p := ids["pjsua"]; p.ID != runjson.ImageID(pj.ConfigDigest) || p.SBOM != "pjsua-sbom" || p.AptSnapshot == nil ||
		p.Base != runjson.PinnedRef(labels["dra-voip.base"]) || p.Upstream.Commit != "1ddb4e0f07f168ee7a943a2d9b7f9a59bd35d77a" {
		t.Errorf("pjsua image: %+v", p)
	}
	if p := r.Build.Pjsua; p == nil || p.ConferenceBackend != "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND" || p.ConfigSiteSHA256 != runjson.SHA256(strings.Repeat("7", 64)) {
		t.Errorf("pjsua build: %+v", p)
	}
	// An archive of another image is refused.
	pj.ConfigDigest = "sha256:" + strings.Repeat("9", 64)
	if err := copyBuildInputs(d, rc.Dir); err == nil || !strings.Contains(err.Error(), "has no config") {
		t.Errorf("another config: %v", err)
	}
}

// run.json has the build of the pjsua that the item's UAs run.
func TestEvidencePjsuaDTLS(t *testing.T) {
	s, d, rc := evidenceRun(t)
	rc.Item = &Item{Item: baseline.Item{CaseID: "M01-DTLS"}}
	writePjsuaBuild(t, rc.Dir)
	for name, body := range map[string]string{"configure-args.txt": "--with-ssl\n", "conf-backend.txt": "PJMEDIA_CONF_SWITCH_BOARD_BACKEND\n",
		"config-site.sha256": strings.Repeat("d", 64) + "  config_site.h\n"} {
		writeFile(t, filepath.Join(rc.Dir, "images", "pjsua-dtls", name), body)
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Build.Pjsua; p == nil || p.ConfigSiteSHA256 != runjson.SHA256(strings.Repeat("d", 64)) {
		t.Errorf("pjsua build %+v, want pjsua-dtls's", p)
	}
}

func TestEvidenceProcesses(t *testing.T) {
	s, d, rc := evidenceRun(t)
	// A call that never ended, as when a UA did not start, ran no process.
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || r.UAs != nil || r.Relays != nil {
		t.Errorf("a call that did not end: %v, %+v, %+v", err, r.UAs, r.Relays)
	}
	s.CallEnd = s.End.Add(-10 * time.Second)
	r, err = Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	pjsua, rtpengine := runjson.ImageID(d.Build.Images[0].ConfigDigest), runjson.ImageID(d.Build.Images[1].ConfigDigest)
	if len(r.UAs) != 2 || r.UAs[0].Host != "ua-1" || r.UAs[1].Host != "ua-2" || r.UAs[0].Image != pjsua ||
		r.UAs[0].WAV != "ua-a-wav" || r.UAs[1].WAVPoll != "ua-b-wav-poll" || r.UAs[1].Argv[0] != "pjsua" {
		t.Errorf("uas: %+v", r.UAs)
	}
	if len(r.Relays) != 2 || r.Relays[0].Host != "worker-a" || r.Relays[1].Host != "worker-b" || r.Relays[0].Image != rtpengine {
		t.Errorf("relays: %+v", r.Relays)
	}
	// M19's relays run RTPengine 26.3.
	d.Build.Images = append(d.Build.Images, lab.ImageRef{Name: "rtpengine-26.3", Ref: g0a.RTPengine263Image, ConfigDigest: cfgOld})
	_, relays, err := processes(d, evidenceCall, &Item{Item: baseline.Item{CaseID: "M19", Variant: "dtls"}}, refs(r.Files))
	if err != nil || len(relays) != 2 || relays[0].Image != cfgOld || relays[1].Image != cfgOld {
		t.Errorf("M19's relays: %+v, %v; want RTPengine 26.3", relays, err)
	}
	// A UA without its recording is left out.
	if err := os.Remove(filepath.Join(rc.Dir, "ua-b/out/rec.wav")); err != nil {
		t.Fatal(err)
	}
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || len(r.UAs) != 1 || r.UAs[0].Name != "ua-a" {
		t.Errorf("ua-b without its recording: %v, %+v", err, r.UAs)
	}
	// The image-id gate stops a measured run before the UAs start.
	s.Gates.NotStarted = []string{"precondition/image-id: ua-1: config differs"}
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.UAs != nil || r.Relays != nil {
		t.Errorf("a run held back: %v, %+v, %+v", err, r.UAs, r.Relays)
	}
}

func TestEvidenceNotStarted(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.Gates.NotStarted = []string{"precondition/image-id: ua-1: config sha256:5 \u00e9"}
	s.PreRun = []PreRunResult{{VM: "ua-1"}, {VM: "ua-2", Reason: "declared-limit/epsilon-rel: ua-2: 25 ms"}}
	r, err := Evidence(s, d, rc, evidenceCall)
	want := []runjson.Reason{"precondition/image-id: ua-1: config sha256:5 ?", "declared-limit/epsilon-rel: ua-2: 25 ms"}
	if err != nil || !slices.Equal(r.NotStarted, want) {
		t.Errorf("got %v, %q, want %q", err, r.NotStarted, want)
	}
}

func TestEvidenceBootFive(t *testing.T) {
	s, d, rc := evidenceRun(t)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	var vms []string
	for _, b := range r.Lab.Boot {
		vms = append(vms, string(b.VM))
		if b.BuildRecordSHA256 != runjson.SHA256(sha([]byte("{}\n"))) || b.KernelPath != testKernel {
			t.Errorf("boot of %s: %+v", b.VM, b)
		}
	}
	if !slices.Equal(vms, lab.G0b().Names()) {
		t.Errorf("boot baselines for %v, want %v", vms, lab.G0b().Names())
	}
	// A build record that lacks a VM leaves run.json invalid.
	d.Build.VMs = d.Build.VMs[1:]
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || !strings.Contains(fmt.Sprint(r.Validate()), "lab.boot: are for") {
		t.Errorf("four boot baselines: %v, %v", err, r.Validate())
	}
	if err := os.Remove(filepath.Join(d.StateDir, "builds", d.Build.BuildID, "build.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Evidence(s, d, rc, evidenceCall); err == nil {
		t.Error("no build record: no error")
	}
}

// The run.json of a run with worker-c in worker-a's place names worker-c.
func TestEvidenceWorkerC(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.Lab = d.Lab.WithWorkerC()
	vm := s.Gates.VMs["worker-a"]
	delete(s.Gates.VMs, "worker-a")
	s.Gates.VMs["worker-c"] = vm
	i := slices.IndexFunc(d.Build.VMs, func(r lab.VMRecord) bool { return r.Name == "worker-a" })
	d.Build.VMs[i].Name = "worker-c"
	d.workerC = strings.Repeat("e", 64)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if err := fmt.Sprint(r.Validate()); strings.Contains(err, "five lab VMs") {
		t.Errorf("Validate() = %s", err)
	}
	if !slices.ContainsFunc(r.Lab.StealTime, func(s runjson.StealTime) bool { return s.Host == "worker-c" && s.File == "steal-worker-c" }) {
		t.Errorf("steal time %+v, want worker-c's", r.Lab.StealTime)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "tap-lm-worker-c-pcap" }) {
		t.Error("no pcap of worker-c's tap in the files")
	}
	for _, b := range r.Lab.Boot {
		if ofC := string(b.BuildRecordSHA256) == d.workerC; ofC != (b.VM == "worker-c") {
			t.Errorf("%s has the build record %s, worker-c.json's is %s", b.VM, b.BuildRecordSHA256, d.workerC)
		}
	}
}

func TestEvidenceStealSix(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.After.StealWindows = []lab.Window{{From: s.Start.Add(-time.Minute), To: s.Start.Add(-30 * time.Second)},
		{From: s.Start.Add(10 * time.Second), To: s.Start.Add(12 * time.Second)}}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, st := range r.Lab.StealTime {
		hosts = append(hosts, string(st.Host))
		if st.File != runjson.ID("steal-"+string(st.Host)) {
			t.Errorf("steal of %s in %s", st.Host, st.File)
		}
	}
	if !slices.Equal(hosts, lab.G0b().StealHosts()) || r.Lab.StealThreshold != 0.10 {
		t.Errorf("steal for %v, threshold %v; want %v, 0.10", hosts, r.Lab.StealThreshold, lab.G0b().StealHosts())
	}
	// Only the window in the run counts.
	m := r.Lab.Maintenance
	if len(m) != 1 || !m[0].From.Equal(s.Start.Add(10*time.Second)) || m[0].Record != "steal-lab-host" || m[0].Source != "steal-time" {
		t.Errorf("maintenance: %+v", m)
	}
}

func TestEvidenceKernelState(t *testing.T) {
	s, d, rc := evidenceRun(t)
	vm := s.After.VMs["ua-2"]
	vm.Kernel.Tainted = 512
	s.After.VMs = maps.Clone(s.After.VMs)
	s.After.VMs["ua-2"], s.After.TaintAdded = vm, 512
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	k := r.Lab.KernelState
	machines := func(rs []runjson.KernelReading) (out []string) {
		for _, kr := range rs {
			out = append(out, string(kr.Host))
		}
		return out
	}
	want := slices.Sorted(slices.Values(append([]string{lab.HostRole}, lab.G0b().Names()...)))
	if !slices.Equal(machines(k.Before), want) || !slices.Equal(machines(k.After), want) || len(k.Declared.Releases) != 6 {
		t.Errorf("kernels before %v, after %v, declared %v; want %v", machines(k.Before), machines(k.After), k.Declared.Releases, want)
	}
	if !k.TaintAdded || k.After[3].Host != "ua-2" || k.After[3].Tainted != 512 || k.Before[0].Record != "kernel-before" || k.After[0].Record != "kernel-after" {
		t.Errorf("kernel state: %+v", k)
	}
	s.Measured = false
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Lab.KernelState.After != nil {
		t.Errorf("a run not measured: %v, after %+v", err, r.Lab.KernelState.After)
	}
}

// run.json names the netem records together, once the calibration ran.
func TestEvidenceNetem(t *testing.T) {
	s, d, rc := evidenceRun(t)
	if err := errors.Join(os.Remove(filepath.Join(rc.Dir, tcQdiscFile)), os.Remove(filepath.Join(rc.Dir, netemCalibrationFile))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file       string
		cal, qdisc runjson.ID
	}{{"", "", ""}, {tcQdiscFile, "", ""}, {netemCalibrationFile, "netem-calibration", "tc-qdisc"}} {
		if tc.file != "" {
			writeFile(t, filepath.Join(rc.Dir, tc.file), "{}\n")
		}
		r, err := Evidence(s, d, rc, evidenceCall)
		if err != nil || r.Lab.NetemCalibration != tc.cal || r.Lab.TCQdisc != tc.qdisc {
			t.Errorf("after %q: netem files %q and %q, %v; want %q and %q", tc.file, r.Lab.NetemCalibration, r.Lab.TCQdisc, err, tc.cal, tc.qdisc)
		}
	}
}

func TestEvidenceGateLinks(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.Gates.Host.Bridge = bridgenf.State{BrNetfilterLoaded: true, Global: &bridgenf.Flags{},
		Bridges: map[string]bridgenf.Flags{lab.MediaBridge: {}, lab.MgmtBridge: {}}}
	s.After.Host.Bridge = s.Gates.Host.Bridge
	s.After.Host.Bridge.Global = &bridgenf.Flags{IPTables: 1}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	bn := r.Lab.BridgeNetfilter
	if b := bn.Before; !b.OK || !b.At.Equal(s.Gates.Host.BridgeAt) || b.File != "bridge-netfilter-before" || b.Global == nil ||
		len(b.Bridges) != 2 || b.Bridges[0].Name != "lab-media" || b.Bridges[1].Name != "lab-mgmt" {
		t.Errorf("before: %+v", b)
	}
	if a := bn.After; a == nil || a.OK || a.Global.BridgeNfCallIptables != 1 || a.File != "bridge-netfilter-after" || !bn.Changed {
		t.Errorf("after: %+v, changed %v", a, bn.Changed)
	}
	if r.Lab.NFTRuleset != "nft-ruleset" || len(r.Lab.HostStateSHA256) != 64 {
		t.Errorf("nft ruleset %q, host state %q", r.Lab.NFTRuleset, r.Lab.HostStateSHA256)
	}
	// The host state is the run's own.
	writeFile(t, filepath.Join(hostRunDir(d, rc), "before", "ip-rule.txt"), "0:\tfrom all lookup local\n5270:\tfrom all lookup 52\n")
	if again, err := Evidence(s, d, rc, evidenceCall); err != nil || again.Lab.HostStateSHA256 == r.Lab.HostStateSHA256 {
		t.Errorf("another host state has the same SHA-256: %v", err)
	}
	writeFile(t, filepath.Join(rc.Dir, schedulingFile), "[]\n")
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil {
		t.Fatal(err)
	}
	paths := map[runjson.RelPath]runjson.FileKind{}
	for _, f := range r.Files {
		paths[f.Path] = f.Kind
	}
	for _, p := range []runjson.RelPath{"lab/gates.json", "lab/verdict.json", "lab/before/revert.json", "lab/before/runs-since-revert.json", schedulingFile} {
		if paths[p] != "lab-record" {
			t.Errorf("%s is a %q file, want lab-record", p, paths[p])
		}
	}
}

func TestEvidenceMonitors(t *testing.T) {
	s, d, rc := evidenceRun(t)
	at := func(sec int) time.Time { return s.Start.Add(time.Duration(sec) * time.Second) }
	for _, src := range []string{"steal-time", "boot-id-change", "kernel-clock-message", "clock-step"} {
		for i, m := range []string{lab.HostRole, "ua-1"} {
			s.Monitors = append(s.Monitors, MonitorRecord{Source: src, Host: m, Ready: true, From: at(-5 + i), To: at(100 - i),
				LastSample: at(99 - i), End: EndStopped})
		}
	}
	s.Monitors[1].End = EndLost // steal-time on ua-1
	s.Monitors = append(s.Monitors, MonitorRecord{Source: "domain-events", Host: "ua-1", Ready: true, End: EndStopped})
	for i, m := range []string{lab.HostRole, "ua-1"} {
		writeFile(t, filepath.Join(rc.Dir, "lab/journal-start-"+m+".json"), fmt.Sprintf(`{"cursor":"c1","bootID":"b-%s","hostNS":%d}`, m, at(-6+i).UnixNano()))
		writeFile(t, filepath.Join(rc.Dir, "lab/journal-end-"+m+".json"), fmt.Sprintf(`{"cursor":"c9","bootID":"b-%s","hostNS":%d}`, m, at(101+i).UnixNano()))
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	got := map[runjson.MaintenanceSource]runjson.Monitor{}
	for _, m := range r.Lab.Monitors {
		got[m.Source] = m
	}
	if len(r.Lab.Monitors) != 4 {
		t.Errorf("monitors for %v, want the four sources", r.Lab.Monitors)
	}
	st := got["steal-time"]
	if st.EndReason != EndLost || !st.From.Equal(at(-4)) || !st.To.Equal(at(99)) || st.ReadyAt == nil || !st.ReadyAt.Equal(at(-4)) ||
		!st.LastSampleAt.Equal(at(98)) || st.File != "lab-monitors" || st.Journals != nil {
		t.Errorf("steal-time: %+v", st)
	}
	want := []runjson.Journal{{Host: "lab-host", CursorFrom: "c1", CursorTo: "c9", BootID: "b-lab-host", CursorFromAt: at(-6).UTC(), CursorToAt: at(101).UTC()},
		{Host: "ua-1", CursorFrom: "c1", CursorTo: "c9", BootID: "b-ua-1", CursorFromAt: at(-5).UTC(), CursorToAt: at(102).UTC()}}
	if j := got["clock-step"].Journals; !slices.Equal(j, want) || !slices.Equal(got["kernel-clock-message"].Journals, want) || got["boot-id-change"].Journals != nil {
		t.Errorf("clock-step journals: %+v", j)
	}
	// A monitor that never got ready has no readyAt.
	s.Monitors[0].Ready = false
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Lab.Monitors[3].Source != "steal-time" || r.Lab.Monitors[3].ReadyAt != nil {
		t.Errorf("a monitor not ready: %v, %+v", err, r.Lab.Monitors)
	}
}

// withProbes gives s the probes of each clock VM: a warm-up, a 10 s
// pre-run window and the run, on the host's clock.
func withProbes(s *Session, rc RunContext) {
	ns := func(t time.Time) int64 { return t.UnixNano() }
	s.Summaries = map[string]clock.Summary{}
	for i, vm := range rc.Sets.Clock {
		from := s.Start.Add(time.Duration(i) * time.Second)
		s.PreRun = append(s.PreRun, PreRunResult{VM: vm, From: HostNS(ns(from)), To: HostNS(ns(from.Add(10 * time.Second))), EpsilonMs: 0.4})
		s.Summaries[vm] = clock.Summary{Count: 40000, Lost: 3, FirstAt: ns(from.Add(-time.Second)), LastAt: ns(s.End.Add(-time.Second)),
			WarmupT1: new(ns(from.Add(-2 * time.Millisecond))), LastT2: ns(s.End.Add(-time.Second)), Feasible: true,
			Steps: clock.Steps{VMFirst: 660, VMLast: 660}, FinalReported: true}
	}
}

func TestEvidenceClocks(t *testing.T) {
	s, d, rc := evidenceRun(t)
	withProbes(&s, rc)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	k := r.Clocks
	if k.R != 0.25 || k.LimitMs != 20 || !slices.Equal(k.Set, []runjson.Name{"ua-1", "ua-2"}) || len(k.Clocksource) != 3 ||
		k.Clocksource[0].Role != "lab-host" || k.Clocksource[2] != (runjson.Clocksource{Host: "ua-2", Role: "vm", Value: "kvm-clock"}) {
		t.Errorf("clocks: %+v", k)
	}
	if len(k.Probes) != 2 {
		t.Fatalf("probes: %+v", k.Probes)
	}
	p, pre := k.Probes[1], s.PreRun[1]
	if p.VM != "ua-2" || p.File != "probe-ua-2" || p.Count != 40000 || p.Lost != 3 || !p.Feasible || !p.FinalReported ||
		p.Steps.VMLast != 660 || p.PreRun.EpsilonMs != 0.4 {
		t.Errorf("ua-2 probes: %+v", p)
	}
	if !p.PreRun.From.Equal(time.Unix(0, int64(pre.From))) || !p.PreRun.To.Equal(time.Unix(0, int64(pre.To))) ||
		!p.FirstAt.Before(p.PreRun.From) || !p.PreRun.WarmupT1.Before(p.PreRun.From) {
		t.Errorf("ua-2 pre-run window %+v, first probe %v", p.PreRun, p.FirstAt)
	}
	if m := r.Lab.Measure; m == nil || !m.From.Equal(k.Probes[0].FirstAt) || !m.To.Equal(p.LastAt) {
		t.Errorf("measure %+v", m)
	}
	// A run the gates held back before its probes has none.
	s.Measured, s.Summaries = false, nil
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Clocks.Probes != nil || r.Lab.Measure != nil || len(r.Clocks.Clocksource) != 3 {
		t.Errorf("a run not measured: %v, %+v", err, r.Clocks)
	}
}

func TestEvidenceReadings(t *testing.T) {
	s, d, rc := evidenceRun(t)
	withProbes(&s, rc)
	sum := s.Summaries["ua-1"]
	last := s.End.Add(-3 * time.Second).UnixNano()
	sum.LastReadingAt, sum.MaxEpsilonMs, sum.Uncovered = &last, 1.25, 1
	s.Summaries["ua-1"] = sum
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	p := r.Clocks.Probes[0]
	if p.LastReadingAt == nil || !p.LastReadingAt.Equal(time.Unix(0, last)) || p.MaxEpsilonMs == nil || *p.MaxEpsilonMs != 1.25 || p.UncoveredReadings != 1 {
		t.Errorf("ua-1 readings: %+v", p)
	}
	// ua-2 has no reading: the run never got to the call.
	if q := r.Clocks.Probes[1]; q.LastReadingAt != nil || q.MaxEpsilonMs != nil {
		t.Errorf("ua-2 without readings: %v, %v", q.LastReadingAt, q.MaxEpsilonMs)
	}
}

func TestEvidenceChrony(t *testing.T) {
	s, d, rc := evidenceRun(t)
	at := func(sec int) time.Time { return s.Start.Add(time.Duration(sec) * time.Second) }
	for i, vm := range rc.Sets.Clock {
		f := s.Gates.VMs[vm]
		f.Convergence = clock.Convergence{From: at(1), To: at(12 + i), Converged: i == 0,
			Last: clock.Tracking{RefID: "0A4E0001", Leap: "Normal", Skew: 1.5 + float64(i), SystemTime: 0.0002}}
		s.Gates.VMs[vm] = f
		s.Monitors = append(s.Monitors, MonitorRecord{Source: "domain-events", Host: vm, Ready: true, From: at(-3 + i), To: at(95 - i), End: EndStopped})
	}
	for _, m := range append([]string{lab.HostRole}, rc.Sets.Clock...) {
		writeFile(t, filepath.Join(rc.Dir, "lab/journal-start-"+m+".json"), fmt.Sprintf(`{"cursor":"%s-1","bootID":"%s-b","realtimeNS":%d,"hostNS":%d}`, m, m, at(-4).UnixNano(), at(-5).UnixNano()))
		writeFile(t, filepath.Join(rc.Dir, "lab/journal-end-"+m+".json"), fmt.Sprintf(`{"cursor":"%s-9","bootID":"%s-b","realtimeNS":%d,"hostNS":%d}`, m, m, at(97).UnixNano(), at(98).UnixNano()))
	}
	s.ClockEvents, s.Stepped = map[string]int{"ua-1": 0, "ua-2": 2}, []string{"ua-2"}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	k := r.Clocks
	cv := k.Convergence
	if cv == nil || cv.Params.RefID != "0A4E0001" || cv.Params.MaxWaitS != 900 || cv.Params.IntervalS != 10 || len(cv.VMs) != 2 {
		t.Fatalf("convergence: %+v", cv)
	}
	if v := cv.VMs[1]; v.VM != "ua-2" || v.Converged || v.Samples != "tracking-ua-2" || !v.WaitTo.Equal(at(13)) || v.Last.SkewPpm != 2.5 {
		t.Errorf("ua-2 convergence: %+v", v)
	}
	if !slices.Equal(k.Tracking, []runjson.ID{"tracking-lab-host", "tracking-ua-1", "tracking-ua-2"}) {
		t.Errorf("tracking: %v", k.Tracking)
	}
	if len(k.Chronyd) != 3 || k.Chronyd[0].Host != lab.HostRole || k.Chronyd[2].Log != "chronyd-ua-2" || k.Chronyd[2].CursorTo != "ua-2-9" ||
		!k.Chronyd[2].CursorToAt.Equal(at(98)) || !k.Chronyd[2].From.Equal(at(-4)) || !k.Chronyd[2].Stepped || k.Chronyd[1].Stepped {
		t.Errorf("chronyd: %+v", k.Chronyd)
	}
	if ev := k.DomainEvents; ev == nil || ev.Count != 2 || ev.File != "domain-events" || !ev.From.Equal(at(-2)) || !ev.To.Equal(at(94)) {
		t.Errorf("domain events: %+v", ev)
	}
	// A run stopped before its monitors and its wait has none of them.
	s.Monitors = nil
	s.Gates.VMs = nil
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Clocks.Convergence != nil || r.Clocks.DomainEvents != nil {
		t.Errorf("a run stopped early: %v, %+v", err, r.Clocks)
	}
}

func TestEvidenceSmokeScope(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.Smoke = []g0a.Check{{Name: "ua-a call confirmed", Detail: "200 OK"}}
	s.Verdict = Judge(s, s.Smoke, nil, nil)
	s.Tail = map[string]TailCoverage{"ua-1": {MarginMs: 150, Covered: true}}
	s.Verdict.Parts[2].Notes = notes(s, "clock")
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range r.Smoke {
		names = append(names, c.Name)
	}
	want := []string{"run", "ua-a call confirmed", "lab precondition", "lab clock", "lab monitors", "lab post-run", "lab cleanup"}
	if !slices.Equal(names, want) || !r.Smoke[0].OK || !strings.Contains(r.Smoke[3].Detail, "wavpoll only") {
		t.Errorf("smoke checks %q, want %q: %+v", names, want, r.Smoke)
	}
	// A run that did not start, or failed a step, did not run.
	s.Execution = []string{"execution/call: pjsua exited 1"}
	s.Gates.NotStarted = []string{"precondition/lab-table: missing"}
	s.Verdict = Judge(s, s.Smoke, nil, nil)
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Smoke[0].OK ||
		r.Smoke[0].Error != "precondition/lab-table: missing; execution/call: pjsua exited 1" || r.Smoke[2].OK {
		t.Errorf("a run held back: %v, %+v", err, r.Smoke)
	}
}

// A smoke run plays seed 0 and records it.
func TestEvidenceSmokeSeed(t *testing.T) {
	s, d, rc := evidenceRun(t)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || r.Seed == nil || r.Seed.Value != 0 {
		t.Errorf("smoke seed %+v, %v; want 0", r.Seed, err)
	}
}

func TestEvidenceItem(t *testing.T) {
	s, d, rc := evidenceRun(t)
	items := baseline.Items("g0b")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "selftest" && it.Variant == "1" })]
	s.Item = &Item{Item: it, Seed: 7, OracleSHA256: strings.Repeat("e", 64)}
	s.CallEnd = s.End.Add(-10 * time.Second)
	s.Verdict = Judge(s, nil, nil, nil)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if r.Purpose != "baseline" || r.CaseID != it.CaseID || r.Variant != runjson.Variant(it.Variant) || r.Seed.Value != 7 ||
		r.OracleSHA256 != runjson.SHA256(s.Item.OracleSHA256) || r.Smoke != nil {
		t.Errorf("identity: %s %s %s %+v %s, smoke %+v", r.Purpose, r.CaseID, r.Variant, r.Seed, r.OracleSHA256, r.Smoke)
	}
	if o := r.Outcome; o == nil || o.Declared != it.Declared || o.Holds || !slices.Equal(o.Reasons, []runjson.Reason{"execution/not-judged: g0run does not judge runs"}) {
		t.Errorf("outcome %+v", o)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "kamailio-variant" }) {
		t.Errorf("no kamailio-variant in %+v", r.Files)
	}
	// The fake run's files make it invalid, but not in these fields.
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^(purpose|caseID|variant|seed|oracleSHA256|outcome|smoke)\b`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
	// A check counts toward nothing, and says so.
	s.Item.Purpose = "check"
	check := runjson.Reason("execution/check-run: g0run lab variant -purpose check counts toward no baseline")
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || !slices.Equal(r.Outcome.NotCounted, []runjson.Reason{check}) || !slices.Contains(r.Outcome.Reasons, check) || r.Purpose != "check" {
		t.Errorf("check: %v, purpose %s, %+v", err, r.Purpose, r.Outcome)
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^(outcome|purpose|environment|caseID)\b`).MatchString(err.Error()) {
		t.Errorf("check run.json: %v", err)
	}
	// A calibration run is measured, not judged: no outcome, no oracle.
	s.Item = &Item{Item: items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "M01" })], Seed: 7, Purpose: "calibration"}
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Purpose != "calibration" || r.Outcome != nil || r.OracleSHA256 != "" ||
		r.Calibration == nil || r.Calibration.Included || r.Seed.Value != 7 {
		t.Errorf("calibration: %v, purpose %s, outcome %+v, oracle %q, calibration %+v", err, r.Purpose, r.Outcome, r.OracleSHA256, r.Calibration)
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^(outcome|purpose|environment|caseID|calibration|oracleSHA256)\b`).MatchString(err.Error()) {
		t.Errorf("calibration run.json: %v", err)
	}
	s.Item = &Item{Item: it, Seed: 7, OracleSHA256: strings.Repeat("e", 64), Purpose: "check"}
	// A run that did not start does not count, for the reasons it gives.
	s.Gates.NotStarted = []string{"precondition/lab-table: missing"}
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || !slices.Equal(r.Outcome.NotCounted, r.NotStarted) || len(r.NotStarted) != 1 {
		t.Errorf("not started: %v, %+v", err, r.Outcome)
	}
}

func TestEvidenceWrapperPremise(t *testing.T) {
	s, d, rc := evidenceRun(t)
	items := baseline.Items("g0b")
	for _, tc := range []struct {
		caseID, variant, log string
		notCounted           []runjson.Reason
	}{
		{"T8", "1.5s", "", []runjson.Reason{"execution/premise: stop-and-cont not reached"}},
		{"T8", "1.5s", "1.0 1.1 START 7\n12.0 12.1 STOP 7\n", []runjson.Reason{"execution/premise: stop-and-cont not reached"}},
		{"T8", "1.5s", "1.0 1.1 START 7\n12.0 12.1 STOP 7\n13.5 13.6 CONT 7\n", nil},
		{"T6", "kill", "1.0 1.1 START 7\n", []runjson.Reason{"execution/premise: wrapper-kill not reached"}},
		{"T6", "kill", "1.0 1.1 START 7\n25.0 25.1 KILL 7\n", nil},
	} {
		it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == tc.caseID && it.Variant == tc.variant })]
		s.Item = &Item{Item: it, Seed: 7, OracleSHA256: strings.Repeat("e", 64)}
		log := filepath.Join(rc.Dir, "ua-b/out/wrapper.log")
		if err := os.Remove(log); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if tc.log != "" {
			writeFile(t, log, tc.log)
		}
		r, err := Evidence(s, d, rc, evidenceCall)
		if err != nil {
			t.Fatal(err)
		}
		listed := slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "ua-b-wrapper-log" && f.Kind == "wrapper-log" })
		if o := r.Outcome; !slices.Equal(o.NotCounted, tc.notCounted) || o.Holds || !slices.Contains(o.Reasons, "execution/not-judged: g0run does not judge runs") ||
			listed != (tc.log != "") {
			t.Errorf("%s %s, wrapper.log %q: outcome %+v, wrapper.log listed %v; want notCounted %q", tc.caseID, tc.variant, tc.log, o, listed, tc.notCounted)
		}
	}
}

func TestEvidenceTapFiles(t *testing.T) {
	s, d, rc := evidenceRun(t)
	writeFile(t, filepath.Join(rc.Dir, "capture", "tap-lm-ua-2.pcap"), "pcap")
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool {
		return f.ID == "tap-lm-ua-2-pcap" && f.Kind == "pcap" && f.Path == "capture/tap-lm-ua-2.pcap"
	}) {
		t.Errorf("files %+v, want ua-2's tap capture as tap-lm-ua-2-pcap", r.Files)
	}
}

func TestEvidenceTapCaptures(t *testing.T) {
	s, d, rc := evidenceRun(t)
	writeTaps(t, rc.Dir, s.Start.Add(5*time.Second), nil)
	r, err := Evidence(s, d, rc, evidenceCall)
	var got []string
	for _, c := range r.Captures {
		got = append(got, fmt.Sprintf("%s %s %s %s %s", c.ID, c.Host, c.Interface, c.PCAP, c.StderrFile))
	}
	want := []string{"tap-lm-cp lab-host lm-cp tap-lm-cp-pcap tap-lm-cp-stderr",
		"tap-lm-worker-a lab-host lm-worker-a tap-lm-worker-a-pcap tap-lm-worker-a-stderr",
		"tap-lm-worker-b lab-host lm-worker-b tap-lm-worker-b-pcap tap-lm-worker-b-stderr",
		"tap-lm-ua-1 lab-host lm-ua-1 tap-lm-ua-1-pcap tap-lm-ua-1-stderr", "tap-lm-ua-2 lab-host lm-ua-2 tap-lm-ua-2-pcap tap-lm-ua-2-stderr"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("captures %q, %v; want %q", got, err, want)
	}
	// No call shows, so each tap has health that is not ready, timed from
	// the run's start, and run.json takes it.
	if len(r.CaptureHealth) != len(want) || slices.ContainsFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool {
		return h.Ready.OK || !h.Ready.CallStartAt.Equal(r.Start)
	}) {
		t.Errorf("health %+v, want %d taps not ready from %s", r.CaptureHealth, len(want), r.Start)
	}
	if err := r.Validate(); err != nil {
		for l := range strings.Lines(err.Error()) {
			if strings.Contains(l, "captureHealth") {
				t.Errorf("run.json refuses the taps' health: %s", l)
			}
		}
	}
}

// writeTaps writes the capture of each VM's tap in dir, a minute from
// start, holding that VM's udps.
func writeTaps(t *testing.T, dir string, start time.Time, udps map[string][]capture.UDP) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "lab/tcpdump-version.txt"), "tcpdump version 4.99.5\nlibpcap version 1.10.5\n")
	for _, vm := range lab.G0b().Names() {
		writeCapture(t, dir, lab.MediaTap(vm), start, udps[vm])
	}
}

// writeCapture writes the capture on iface in dir, a minute from start,
// holding udps.
func writeCapture(t *testing.T, dir, iface string, start time.Time, udps []capture.UDP) {
	t.Helper()
	pcap, stderr, exit, record := captureFiles(dir, iface)
	writeFile(t, pcap, string(pcapOf(t, udps)))
	writeFile(t, stderr, fmt.Sprintf("tcpdump: listening on %s, link-type EN10MB (Ethernet)\n%d packets captured\n0 packets dropped by kernel\n",
		iface, len(udps)))
	writeFile(t, exit, "0\n")
	writeFile(t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Argv":["sudo","tcpdump","--immediate-mode"]}`,
		start.Format(time.RFC3339Nano), start.Add(59*time.Second).Format(time.RFC3339Nano), start.Add(time.Minute).Format(time.RFC3339Nano)))
}

// tapCall is ua-a calling callee through relay-1 for 2 s from t0, as each
// VM's tap sees it: what is to or from that VM. RTP goes every 20 ms each
// way but from callee in its second 300 ms.
func tapCall(t0 time.Time, callee string) map[string][]capture.UDP {
	top := topology.G0b()
	cu, _ := top.UA(callee)
	sip := func(h topology.Host) netip.AddrPort { return netip.AddrPortFrom(h.IP, top.SIPPort) }
	a, b, kam := sip(top.UAs[0].Host), sip(cu.Host), sip(top.Kamailio)
	rtp := func(ip netip.Addr, port uint16) netip.AddrPort { return netip.AddrPortFrom(ip, port) }
	aRTP, bRTP := rtp(top.UAs[0].IP, 4000), rtp(cu.IP, 4000)
	forA, forB := rtp(top.Relays[0].IP, 20002), rtp(top.Relays[0].IP, 20000)
	msg := func(start, cseq string, media netip.AddrPort) []byte {
		var body string
		if media.IsValid() {
			body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", media.Addr(), media.Addr(), media.Port())
		}
		return fmt.Appendf(nil, "%s\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK1\r\nFrom: <sip:ua-a@%s>;tag=a\r\nTo: <sip:%s@%s>\r\n"+
			"Call-ID: c1\r\nCSeq: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
			start, a, a.Addr(), callee, b.Addr(), cseq, len(body), body)
	}
	uri := fmt.Sprintf(" sip:%s@%s SIP/2.0", callee, b.Addr())
	inv, ack, bye := "INVITE"+uri, "ACK"+uri, "BYE"+uri
	var all []capture.UDP
	add := func(ms int, src, dst netip.AddrPort, payload []byte) {
		all = append(all, capture.UDP{At: t0.Add(time.Duration(ms) * time.Millisecond), Src: src, Dst: dst, Payload: payload})
	}
	add(0, a, kam, msg(inv, "1 INVITE", aRTP))
	add(1, kam, b, msg(inv, "1 INVITE", forB))
	add(2, b, kam, msg("SIP/2.0 200 OK", "1 INVITE", bRTP))
	add(3, kam, a, msg("SIP/2.0 200 OK", "1 INVITE", forA))
	add(4, a, kam, msg(ack, "1 ACK", netip.AddrPort{}))
	add(5, kam, b, msg(ack, "1 ACK", netip.AddrPort{}))
	for ms := 20; ms < 2000; ms += 20 {
		for _, l := range [][2]netip.AddrPort{{aRTP, forA}, {forA, aRTP}, {bRTP, forB}, {forB, bRTP}} {
			if l[0] != bRTP || ms < 1000 || ms >= 1300 {
				add(ms, l[0], l[1], []byte{0x80})
			}
		}
	}
	add(2000, a, kam, msg(bye, "2 BYE", netip.AddrPort{}))
	add(2001, kam, b, msg(bye, "2 BYE", netip.AddrPort{}))
	add(2002, b, kam, msg("SIP/2.0 200 OK", "2 BYE", netip.AddrPort{}))
	add(2003, kam, a, msg("SIP/2.0 200 OK", "2 BYE", netip.AddrPort{}))
	out := map[string][]capture.UDP{}
	for _, vm := range lab.G0b().VMs {
		for _, u := range all {
			if slices.Contains(vm.Media, u.Src.Addr()) || slices.Contains(vm.Media, u.Dst.Addr()) {
				out[vm.Name] = append(out[vm.Name], u)
			}
		}
	}
	return out
}

// tapsAt are the captures of each VM's tap, whole around tapCall(t0).
func tapsAt(t0 time.Time) []runjson.Capture {
	var taps []runjson.Capture
	for _, vm := range lab.G0b().Names() {
		taps = append(taps, runjson.Capture{ID: runjson.ID(tapID(vm)), Start: t0.Add(-time.Second), End: t0.Add(5 * time.Second),
			Stop: runjson.CaptureStop{Signal: "SIGINT", At: new(t0.Add(4 * time.Second))}, ImmediateMode: true, StatsPrinted: true,
			TailComplete: true, KernelDrops: new(0), LastPacketAt: new(t0.Add(3 * time.Second))})
	}
	return taps
}

func TestTapHealth(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	taps := tapsAt(t0)
	var got []string
	for _, h := range tapHealth(taps, tapCall(t0, "ua-b"), lab.G0b(), topology.G0b(), evidenceCall, time.Time{}, nil, nil) {
		got = append(got, fmt.Sprintf("%s ready %v sip %v invite %v rtp %v control %q gaps %d whole %v", h.Capture, h.Ready.OK,
			h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.RTPBothWays, h.Continuity.Control, len(h.Continuity.Gaps), h.Whole()))
	}
	want := []string{
		`tap-lm-cp ready true sip true invite true rtp false control "" gaps 0 whole true`,
		`tap-lm-worker-a ready true sip false invite false rtp true control "ua-a and ua-b rtp to relay-1" gaps 0 whole true`,
		`tap-lm-worker-b ready false sip false invite false rtp false control "" gaps 0 whole false`,
		`tap-lm-ua-1 ready true sip true invite true rtp false control "ua-a rtp" gaps 0 whole true`,
		`tap-lm-ua-2 ready true sip true invite true rtp false control "ua-b rtp" gaps 1 whole false`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("health\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Without a call the taps are not ready, timed from the run's start.
	start := t0.Add(-time.Minute)
	h := tapHealth(taps, map[string][]capture.UDP{}, lab.G0b(), topology.G0b(), evidenceCall, start, nil, nil)
	if len(h) != len(taps) || slices.ContainsFunc(h, func(h runjson.CaptureHealth) bool { return h.Ready.OK || !h.Ready.CallStartAt.Equal(start) }) {
		t.Errorf("no call: %+v, want %d taps not ready from %s", h, len(taps), start)
	}
}

// On the G2 path the tap of the relay in the caller's set carries the
// call and the other relay's stays idle. Without a set neither tap says so,
// and each has the health it has as the caller's relay's.
func TestTapHealthG2(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	top := topology.G0b()
	top.G2 = true
	for set, want := range map[int]string{top.Relays[0].SetID: "carrier idle", top.Relays[1].SetID: "idle carrier"} {
		top.Sets = map[string]int{"ua-a": set, "ua-b": set}
		var got []string
		for _, h := range tapHealth(tapsAt(t0), tapCall(t0, "ua-b"), lab.G0b(), top, evidenceCall, time.Time{}, nil, nil) {
			if h.Expect != "" {
				got = append(got, string(h.Expect))
			}
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("set %d: worker-a and worker-b expect %q, want %q", set, g, want)
		}
	}
	top.G2 = false
	for _, h := range tapHealth(tapsAt(t0), tapCall(t0, "ua-b"), lab.G0b(), top, evidenceCall, time.Time{}, nil, nil) {
		if h.Expect != "" {
			t.Errorf("on the G0b path %s is expected to be %s, want none", h.Capture, h.Expect)
		}
	}
	top.G2, top.Sets = true, nil
	pause := &runjson.Interval{From: t0.Add(time.Second), To: t0.Add(1290 * time.Millisecond)}
	for _, tc := range []struct {
		pause         *runjson.Interval
		relay, callee string
	}{
		{nil, "ua-a and ua-b rtp to the relay", "ua-b rtp"},
		{pause, "ua-a and ua-b rtp to the relay and its rtp to ua-b", "ua-b rtp and the relay rtp to ua-b"},
	} {
		slices.Reverse(top.Relays) // the order of the relays has no part in it
		want := []string{"tap-lm-cp  true ", "tap-lm-worker-a  true " + tc.relay, "tap-lm-worker-b  false " + tc.relay, "tap-lm-ua-1  true ua-a rtp", "tap-lm-ua-2  true " + tc.callee}
		var got []string
		for _, h := range tapHealth(tapsAt(t0), tapCall(t0, "ua-b"), lab.G0b(), top, evidenceCall, time.Time{}, nil, tc.pause) {
			got = append(got, fmt.Sprintf("%s %s %v %s", h.Capture, h.Expect, h.Ready.OK, h.Continuity.Control))
		}
		if !slices.Equal(got, want) {
			t.Errorf("no set: health\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// A G2 run's call is judged on the topology with Kamailio's pick, or on one
// that names no relay for it.
func TestCallTopology(t *testing.T) {
	d := Deps{Topology: topology.G0b()}
	dir := t.TempDir()
	chosen := topology.G0b()
	chosen.Sets = map[string]int{"ua-a": 9}
	b, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, topologyFile), string(b))
	for _, g2 := range []bool{false, true} {
		d.G2 = g2
		got, err := callTopology(d, dir, []g0a.Call{m01})
		if err != nil || (got.Sets["ua-a"] == 9) != g2 {
			t.Errorf("G2 %v: caller's set %d, %v", g2, got.Sets["ua-a"], err)
		}
	}
	d.Topology.Sets = map[string]int{"ua-a": 1, "ua-c": 2}
	got, err := callTopology(d, t.TempDir(), []g0a.Call{m01})
	if want := map[string]int{"ua-c": 2}; err != nil || !maps.Equal(got.Sets, want) || d.Topology.Sets["ua-a"] != 1 {
		t.Errorf("no topology.json: sets %v, %v; want %v, and the run's as they were", got.Sets, err, want)
	}
	writeFile(t, filepath.Join(dir, topologyFile), string(b[:len(b)-1]))
	if got, err := callTopology(d, dir, []g0a.Call{m01}); err == nil {
		t.Errorf("a topology.json cut short: sets %v, want an error", got.Sets)
	}
}

// A G2 run records its calls on the topology with the relay Kamailio chose.
// Without topology.json the caller has no set.
func TestEvidenceG2CallTopology(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.G2 = true
	chosen := d.Topology
	chosen.Sets = map[string]int{"ua-a": 9, "ua-b": 9}
	b, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	writeG2Kamailio(t, rc.Dir)
	old := recordBridgeCalls
	t.Cleanup(func() { recordBridgeCalls = old })
	set := -1
	recordBridgeCalls = func(_ *runjson.Run, _ string, t topology.Topology, _ []g0a.Call, _ []runjson.Marker, _ *nat.NAT) error {
		set = t.Sets["ua-a"]
		return nil
	}
	if _, err := Evidence(s, d, rc, evidenceCall); err != nil || set != 0 {
		t.Errorf("no topology.json: calls recorded with ua-a in set %d, %v; want none", set, err)
	}
	writeFile(t, filepath.Join(rc.Dir, topologyFile), string(b))
	if _, err := Evidence(s, d, rc, evidenceCall); err != nil || set != 9 {
		t.Errorf("calls recorded with ua-a in set %d, %v; want 9", set, err)
	}
}

// TestTapHealthPause checks T8's taps: tapCall's ua-b sends nothing from
// 1000 to 1300 ms, as a wrapper's STOP and CONT make it.
func TestTapHealthPause(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	in := func(u capture.UDP, from, to int) bool { return !u.At.Before(at(from)) && u.At.Before(at(to)) }
	top := topology.G0b()
	aRTP, bRTP := netip.AddrPortFrom(top.UAs[0].IP, 4000), netip.AddrPortFrom(top.UAs[1].IP, 4000)
	forA, forB := netip.AddrPortFrom(top.Relays[0].IP, 20002), netip.AddrPortFrom(top.Relays[0].IP, 20000)
	// blocked drops ua-a's RTP at the bridge from 500 to 1900 ms, as T8's
	// 400 ms variant does, and stops ua-b from 1000 ms to until: the relay's
	// and ua-b's taps carry nothing then.
	blocked := func(until int) map[string][]capture.UDP {
		udps := tapCall(t0, "ua-b")
		for _, vm := range []string{"worker-a", "ua-2"} {
			udps[vm] = slices.DeleteFunc(udps[vm], func(u capture.UDP) bool {
				return (u.Src == aRTP || u.Src == forB) && in(u, 500, 1900) || (u.Src == bRTP || u.Src == forA) && in(u, 1000, until)
			})
		}
		return udps
	}
	heard := blocked(1420)
	heard["ua-2"] = append(heard["ua-2"], capture.UDP{At: at(1200), Src: netip.AddrPortFrom(top.UAs[1].IP, 4001), Dst: netip.AddrPortFrom(top.Relays[0].IP, 20001)})
	callerLost := tapCall(t0, "ua-b")
	callerLost["ua-1"] = slices.DeleteFunc(callerLost["ua-1"], func(u capture.UDP) bool { return in(u, 950, 1350) })
	relay, ua := `tap-lm-worker-a control "ua-a and ua-b rtp to relay-1 and its rtp to ua-b" `, `tap-lm-ua-1 control "ua-a rtp" `
	ub := `tap-lm-ua-2 control "ua-b rtp and relay-1 rtp to ua-b" `
	for _, c := range []struct {
		name       string
		udps       map[string][]capture.UDP
		stop, cont int
		want       string
	}{
		{"callee stopped", tapCall(t0, "ua-b"), 1000, 1290, relay + "gaps 0 whole true|" + ua + "gaps 0 whole true|" + ub + "gaps 0 whole true"},
		{"callee stopped, caller blocked", blocked(1420), 1000, 1400, relay + "gaps 0 whole true|" + ua + "gaps 0 whole true|" + ub + "gaps 0 whole true"},
		// Silent 300 ms past the pause, 200 ms past its slack.
		{"silent past the pause", blocked(1700), 1000, 1400, relay + "gaps 1 whole false|" + ua + "gaps 0 whole true|" + ub + "gaps 1 whole false"},
		{"a packet in the pause", heard, 1000, 1400, relay + "gaps 0 whole true|" + ua + "gaps 0 whole true|" + ub + "gaps 1 whole false"},
		{"caller's tap lost its rtp", callerLost, 1000, 1290, relay + "gaps 0 whole true|" + ua + "gaps 1 whole false|" + ub + "gaps 0 whole true"},
	} {
		pause := &runjson.Interval{From: at(c.stop), To: at(c.cont)}
		var got []string
		for _, h := range tapHealth(tapsAt(t0), c.udps, lab.G0b(), top, evidenceCall, time.Time{}, nil, pause) {
			if h.Capture == "tap-lm-worker-a" || h.Capture == "tap-lm-ua-1" || h.Capture == "tap-lm-ua-2" {
				got = append(got, fmt.Sprintf("%s control %q gaps %d whole %v", h.Capture, h.Continuity.Control, len(h.Continuity.Gaps), h.Whole()))
			}
		}
		if g := strings.Join(got, "|"); g != c.want {
			t.Errorf("%s: health\n%s\nwant\n%s", c.name, g, c.want)
		}
	}
}

func TestWrapperPause(t *testing.T) {
	dir := t.TempDir()
	log := "1797105900.715129 1797105900.715332 START 6\n1797105910.790530 1797105910.790603 STOP 6\n1797105911.193556 1797105911.193697 CONT 6\n"
	name := filepath.Join(dir, "wrapper.log")
	if err := os.WriteFile(name, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	want := runjson.Interval{From: time.Unix(1797105910, 790603000).UTC(), To: time.Unix(1797105911, 193556000).UTC()}
	if got := wrapperPause(wrapperLog(name)); got == nil || !got.From.Equal(want.From) || !got.To.Equal(want.To) {
		t.Errorf("pause %+v, want %+v", got, want)
	}
	if err := os.WriteFile(name, []byte(log[:strings.Index(log, "1797105911")]), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := wrapperPause(wrapperLog(name)); got != nil {
		t.Errorf("pause without CONT %+v, want none", got)
	}
}

// fakeBridgeCalls makes the bridge capture show call c with a relay port
// and a direction each way, and records the run directory and calls.
func fakeBridgeCalls(t *testing.T, got *[]string) {
	old := recordBridgeCalls
	t.Cleanup(func() { recordBridgeCalls = old })
	recordBridgeCalls = func(r *runjson.Run, dir string, _ topology.Topology, calls []g0a.Call, _ []runjson.Marker, _ *nat.NAT) error {
		*got = append(*got, fmt.Sprint(dir, calls))
		r.Resolved.CallIDs, r.Events.Calls = []string{"call-1"}, 1
		for _, ua := range []string{"ua-a", "ua-b"} {
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, runjson.RelayPort{Relay: "relay-1", CallID: "call-1", UA: ua, Component: "rtp", Port: 20000})
		}
		r.Directions = []runjson.Direction{{CallID: "call-1", From: "ua-a", To: "ua-b"}, {CallID: "call-1", From: "ua-b", To: "ua-a"}}
		return nil
	}
}

func TestEvidenceBridgeCalls(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	var got []string
	fakeBridgeCalls(t, &got)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprint(rc.Dir, []g0a.Call{evidenceCall}); !slices.Equal(got, []string{want}) || len(r.Directions) != 2 || len(r.Resolved.RelayPorts) != 2 {
		t.Errorf("bridge calls read %q, want %q; directions %+v, relay ports %+v", got, want, r.Directions, r.Resolved.RelayPorts)
	}
}

// In X01's variant second the bridge call and ua-2's tap health are those
// of the caller's call with ua-d, which answers.
func TestEvidenceForkCall(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	rc.Item = &Item{Item: baseline.Item{CaseID: "X01", Variant: "second"}}
	s.Item = rc.Item
	var got []string
	fakeBridgeCalls(t, &got)
	writeTaps(t, rc.Dir, s.Start.Add(5*time.Second), tapCall(s.Start.Add(10*time.Second), "ua-d"))
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	answered := g0a.Call{Caller: "ua-a", Callee: "ua-d", Duration: evidenceCall.Duration}
	if want := fmt.Sprint(rc.Dir, []g0a.Call{answered}); !slices.Equal(got, []string{want}) {
		t.Errorf("bridge calls read %q, want %q", got, want)
	}
	i := slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "tap-lm-ua-2" })
	if i < 0 {
		t.Fatalf("health %+v, want one of tap-lm-ua-2", r.CaptureHealth)
	}
	h := r.CaptureHealth[i]
	if !h.Ready.OK || !h.Ready.InviteAndOK || h.Continuity.Control != "ua-d rtp" {
		t.Errorf("tap-lm-ua-2 ready %v, invite and ok %v, control %q; want ready, invite and ok, control %q",
			h.Ready.OK, h.Ready.InviteAndOK, h.Continuity.Control, "ua-d rtp")
	}
}

// A UA that left no record measured nothing; the rest of the run is
// still recorded and holds to Validate in what that changes. The fake run
// has no chronyd records at all.
func TestEvidenceUnrecordedUA(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	var got []string
	fakeBridgeCalls(t, &got)
	if err := os.Remove(filepath.Join(rc.Dir, "ua-b/out/wavpoll.txt")); err != nil {
		t.Fatal(err)
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.UAs) != 1 || r.UAs[0].Name != "ua-a" || len(r.Resolved.RelayPorts) != 1 || r.Resolved.RelayPorts[0].UA != "ua-a" ||
		len(r.Directions) != 0 || !slices.Equal(r.Clocks.Set, []runjson.Name{"ua-1"}) {
		t.Errorf("uas %+v, relay ports %+v, directions %+v, clock set %v", r.UAs, r.Resolved.RelayPorts, r.Directions, r.Clocks.Set)
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`not in uas|(?m)^(clocks\.set|clocks\.clocksource|uas)\b`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
}

// worker-a, whose clock times a relay stop, stays in the clock set: no
// UA runs on it.
func TestEvidenceWorkerClock(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	fakeBridgeCalls(t, new([]string))
	rc.Sets.Clock = append(rc.Sets.Clock, "worker-a")
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || !slices.Equal(r.Clocks.Set, []runjson.Name{"ua-1", "ua-2", "worker-a"}) {
		t.Errorf("clock set %v, %v", r.Clocks.Set, err)
	}
}

func TestEvidenceRunWindows(t *testing.T) {
	s, d, rc := evidenceRun(t)
	ua2 := s.After.VMs["ua-2"]
	ua2.Kernel.BootID = "ua-2-second-boot"
	s.After.VMs = maps.Clone(s.After.VMs)
	s.After.VMs["ua-2"] = ua2
	s.BootChanged, s.After.BootIDChanged, s.Stepped = []string{"ua-2"}, []string{"ua-2"}, []string{"ua-1"}
	s.Monitors = []MonitorRecord{{Source: "kernel-clock-message", Host: "cp", Samples: 2}, {Source: "kernel-clock-message", Host: "ua-1"}}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range r.Lab.Maintenance {
		if m.Record == "" || !m.From.Equal(r.Start) || !m.To.Equal(r.End) {
			t.Errorf("window %+v: want a record and the whole run", m)
		}
		got = append(got, string(m.ID))
	}
	if want := []string{"boot-id-change-ua-2", "clock-step-ua-1", "kernel-clock-message-cp"}; !slices.Equal(got, want) {
		t.Errorf("windows %q, want %q", got, want)
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^lab\.maintenance`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
}

func TestWriteRunJSONRefusesInvalid(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.Build.Commit = ""
	err := labOps{d}.writeRunJSON(rc, s, evidenceCall)
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "commits.lab: is required") {
		t.Errorf("got %v, want one line naming commits.lab", err)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, "run.json")); !os.IsNotExist(err) {
		t.Errorf("an invalid run.json was left: %v", err)
	}
}

// A run whose case reverted worker-a does without that VM's steal time
// samples, and any other run needs those of every machine.
func TestWriteRunJSONReverted(t *testing.T) {
	const (
		revert = `{"vm": "worker-a", "name": "d14", "op": "revert", "started": "2026-12-07T12:00:30Z", "ended": "2026-12-07T12:00:31Z"}`
		want   = "lab.stealTime: are for"
	)
	for _, tc := range []struct {
		name, record, gone, want string
	}{
		{"reverted", revert, "worker-a", ""},
		{"no revert", "", "worker-a", want},
		{"another VM", revert, "worker-b", want},
		{"a revert that goes on", "\n", "worker-a", "lab/reverted.json: unexpected end of JSON input"},
		{"a snapshot", strings.Replace(revert, `"revert"`, `"snapshot"`, 1), "worker-a", `its step is "snapshot", not a revert`},
		{"before the run", strings.Replace(revert, "12:00:30", "11:00:30", 1), "worker-a", "lab.reverted.at: lies outside the run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d, rc := evidenceRun(t)
			rc.Reverted = filepath.Join(t.TempDir(), "revert.json")
			if tc.record != "" {
				writeFile(t, rc.Reverted, tc.record)
			}
			if err := os.Remove(filepath.Join(rc.Dir, "lab", "steal-"+tc.gone+".txt")); err != nil {
				t.Fatal(err)
			}
			err := fmt.Sprint(labOps{d}.writeRunJSON(rc, s, evidenceCall))
			if tc.want == "" && regexp.MustCompile(`lab\.(stealTime|reverted)|reverted\.json`).MatchString(err) || !strings.Contains(err, tc.want) {
				t.Errorf("writeRunJSON() = %s, want %q", err, tc.want)
			}
		})
	}
}

// run.json names the VM, the time and the record of the case's revert.
func TestEvidenceReverted(t *testing.T) {
	s, d, rc := evidenceRun(t)
	rc.Reverted = "revert.json"
	at := s.Start.Add(25 * time.Second)
	if err := lab.WriteRecord(filepath.Join(rc.Dir, revertedFile), labctl.WorkerStep{VM: "worker-a", Op: "revert", Started: at}); err != nil {
		t.Fatal(err)
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if want := (runjson.Reverted{VM: "worker-a", At: at, Record: "reverted"}); r.Lab.Reverted == nil || *r.Lab.Reverted != want {
		t.Errorf("reverted %+v, want %+v", r.Lab.Reverted, want)
	}
	if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "reverted" && f.Path == revertedFile }) {
		t.Errorf("no %s in the files", revertedFile)
	}
}

// A run of g2.cfg that kept no topology leaves no run.json, and its error
// names the file.
func TestWriteRunJSONNoTopology(t *testing.T) {
	s, d, rc := evidenceRun(t)
	rc.Item = &Item{Item: baseline.Item{CaseID: "M01"}}
	writeFile(t, filepath.Join(rc.Dir, g0a.G2Cfg), "")
	if err := (labOps{d}).writeRunJSON(rc, s, evidenceCall); err == nil || !strings.Contains(err.Error(), "topology.json") {
		t.Errorf("writeRunJSON() = %v, want that topology.json is missing", err)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, "run.json")); !os.IsNotExist(err) {
		t.Errorf("a run.json was left: %v", err)
	}
}

func TestEvidenceTools(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.Build.Images[0].Kind = "archive"
	writeFile(t, filepath.Join(rc.Dir, "images/pjsua", labelsFile), `{"dra-voip.upstream.version":"2.18-9-g1ddb4e0f"}`)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || r.Build.Tools.Tcpdump != "" || r.Build.Tools.Pjsua != "2.18-9-g1ddb4e0f" {
		t.Errorf("a run without the tcpdump version: %v, %+v", err, r.Build.Tools)
	}
	writeFile(t, filepath.Join(rc.Dir, "lab/tcpdump-version.txt"), "tcpdump version 4.99.5\nlibpcap version 1.10.5 (with TPACKET_V3)\nOpenSSL 3.5.1\n")
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil || r.Build.Tools.Tcpdump != "4.99.5" || r.Build.Tools.Libpcap != "1.10.5" {
		t.Errorf("tools: %v, %+v", err, r.Build.Tools)
	}
}

func TestRecordBuild(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rc := RunContext{RunID: "20261207T120000Z-ab12", Dir: t.TempDir()}
	f := newLabFake(t)
	var dumpErr error
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case where == "" && cmd == "sudo -n -- tcpdump --version":
			return "tcpdump version 4.99.5\nlibpcap version 1.10.5\n", nil, true
		case where == "cp" && strings.HasSuffix(cmd, "exec -n kube-system kamailio-cp -c kamailio -- kamailio -c -f /cfg/g0.cfg"):
			return "key " + home + "/.ssh/id\nlog " + rc.Dir + "/x\nconfig file ok, exiting...\n", nil, true
		case where == "cp" && strings.HasSuffix(cmd, "exec -n kube-system kamailio-cp -c kamailio -- cat /cfg/g0.cfg /cfg/g0-sets.cfg /cfg/g0-variant.cfg"):
			return "g0 and sets\n", nil, true
		case where != "" && cmd == "sudo -n sha256sum -- /var/lib/kubelet/config.yaml /etc/containerd/config.toml":
			return strings.Repeat("a", 64) + "  /var/lib/kubelet/config.yaml\n" + strings.Repeat("b", 64) + "  /etc/containerd/config.toml\n", nil, true
		case where != "" && cmd == "sudo -n containerd config dump":
			return fmt.Sprintf("[plugins.x.containerd.runtimes.runc.options]\nSystemdCgroup = %v\n", where != "worker-b"), dumpErr, true
		}
		return "", nil, false
	}
	writeFile(t, filepath.Join(rc.Dir, "lab", "gates.json"), "{}")
	writeFile(t, filepath.Join(rc.Dir, "logs", "dravoip-g0b-kamailio.log"), "")
	o := labOps{testDeps(t, f)}
	// A run held back by its gates has no Kamailio to ask.
	if err := o.recordBuild(context.Background(), rc, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, g0a.KamailioCheckLog)); !os.IsNotExist(err) || slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "kamailio-cp") }) {
		t.Errorf("asked Kamailio of a run without its workload: %v, %q", err, f.calls)
	}
	if err := o.recordBuild(context.Background(), rc, true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "kamailio/read-end.cfg")); err != nil || string(b) != "g0 and sets\n" {
		t.Errorf("config at the end: %q, %v", b, err)
	}
	if _, g2, err := ownTopology(rc.Dir); g2 || err != nil {
		t.Errorf("a run of g0.cfg reads as one of g2.cfg: %v, %v", g2, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/tcpdump-version.txt")); err != nil || !strings.HasPrefix(string(b), "tcpdump version 4.99.5") {
		t.Errorf("tcpdump-version.txt: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, g0a.KamailioCheckLog)); err != nil || string(b) != "key ~/.ssh/id\nlog ./x\nconfig file ok, exiting...\n" {
		t.Errorf("%s: %q, %v", g0a.KamailioCheckLog, b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/kube-configs.sha256")); err != nil || strings.Count(string(b), "\n") != 6 || strings.Contains(string(b), "ua-") ||
		!strings.HasPrefix(string(b), "cp "+strings.Repeat("a", 64)) {
		t.Errorf("kube-configs.sha256: %q, %v", b, err)
	}
	var cgroups map[string]bool
	if b, err := os.ReadFile(filepath.Join(rc.Dir, systemdCgroupFile)); err != nil || json.Unmarshal(b, &cgroups) != nil ||
		!maps.Equal(cgroups, map[string]bool{"cp": true, "worker-a": true, "worker-b": false}) {
		t.Errorf("%s: %s, %v", systemdCgroupFile, b, err)
	}
	dumpErr = errors.New("containerd: no config")
	if err := o.recordBuild(context.Background(), rc, false); !errors.Is(err, dumpErr) {
		t.Errorf("a node without its containerd config: %v", err)
	}
}

func TestEvidenceKubeConfigs(t *testing.T) {
	s, d, rc := evidenceRun(t)
	sums := func(worker string) string {
		var b strings.Builder
		for _, vm := range []string{"cp", "worker-a", "worker-b"} {
			k := strings.Repeat("a", 64)
			if vm == "worker-b" {
				k = worker
			}
			b.WriteString(vm + " " + k + "  /var/lib/kubelet/config.yaml\n" + vm + " " + strings.Repeat("b", 64) + "  /etc/containerd/config.toml\n")
		}
		return b.String()
	}
	writeFile(t, filepath.Join(rc.Dir, "lab/kube-configs.sha256"), sums(strings.Repeat("a", 64)))
	for _, tc := range []struct {
		nodes string
		want  bool
		err   string
	}{
		{`{"cp": true, "worker-a": true, "worker-b": true}`, true, ""},
		{`{"cp": true, "worker-a": false, "worker-b": true}`, false, ""},
		{`{"cp": true, "worker-a": true}`, false, "no containerd config of worker-b"},
	} {
		writeFile(t, filepath.Join(rc.Dir, systemdCgroupFile), tc.nodes)
		r, err := Evidence(s, d, rc, evidenceCall)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %v, want %q", tc.nodes, err, tc.err)
			}
			continue
		}
		if k := r.Build.Kubernetes; err != nil || k.KubeletConfigSHA256 != runjson.SHA256(strings.Repeat("a", 64)) ||
			k.ContainerdConfigSHA256 != runjson.SHA256(strings.Repeat("b", 64)) || k.SystemdCgroup != tc.want {
			t.Errorf("%s: %v, %+v", tc.nodes, err, k)
		}
	}
	writeFile(t, filepath.Join(rc.Dir, "lab/kube-configs.sha256"), sums(strings.Repeat("c", 64)))
	if _, err := Evidence(s, d, rc, evidenceCall); err == nil || !strings.Contains(err.Error(), "2 SHA-256 of /var/lib/kubelet/config.yaml") {
		t.Errorf("worker-b's kubelet config differs: %v", err)
	}
	// worker-b was not read: the other two do not stand for the cluster.
	all := sums(strings.Repeat("a", 64))
	writeFile(t, filepath.Join(rc.Dir, "lab/kube-configs.sha256"), all[:strings.Index(all, "worker-b ")])
	if _, err := Evidence(s, d, rc, evidenceCall); err == nil || !strings.Contains(err.Error(), "from worker-b") {
		t.Errorf("worker-b not read: %v", err)
	}
}

func TestEvidenceKamailio(t *testing.T) {
	s, d, rc := evidenceRun(t)
	if err := os.Remove(filepath.Join(rc.Dir, g0a.KamailioCheckLog)); err != nil {
		t.Fatal(err)
	}
	if r, err := Evidence(s, d, rc, evidenceCall); err != nil || r.Kamailio != nil {
		t.Errorf("a run without kamailio -c: %v, %+v", err, r.Kamailio)
	}
	writeFile(t, filepath.Join(rc.Dir, g0a.KamailioCheckLog), "config file ok, exiting...\n")
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	k := r.Kamailio
	if k == nil || k.Image != runjson.ImageID(d.Build.Images[2].ConfigDigest) || k.CfgSHA256 != runjson.SHA256(sha(kamailio.G0)) ||
		len(k.CfgReads) != 4 || k.CfgReads[3].At != "end" || k.Modparams["rtpengine.ping_interval"] != "60" {
		t.Errorf("kamailio: %+v", k)
	}
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		name := filepath.Join(rc.Dir, kamailioReadFile(at))
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return string(f.Path) == kamailioReadFile(at) }) {
			t.Errorf("run.json does not list %s", kamailioReadFile(at))
		}
		writeFile(t, name, string(kamailio.G0))
		if _, err := Evidence(s, d, rc, evidenceCall); err == nil || !strings.Contains(err.Error(), "did not have the run's config") {
			t.Errorf("another config at the %s: %v", at, err)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if _, err := Evidence(s, d, rc, evidenceCall); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("no read at the %s: %v", at, err)
		}
		writeFile(t, name, string(kamailio.G0)+"kamailio-sets\nkamailio-variant\n")
	}
}

// emptyPCAP is a pcap with no packet: no call to judge a capture's health by.
var emptyPCAP = []byte{0xd4, 0xc3, 0xb2, 0xa1, 2, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 0, 1, 0, 0, 0}

func TestEvidenceBridgeCapture(t *testing.T) {
	s, d, rc := evidenceRun(t)
	writeFile(t, filepath.Join(rc.Dir, "capture/bridge.pcap"), string(emptyPCAP))
	writeFile(t, filepath.Join(rc.Dir, "capture/tcpdump.stderr"), "tcpdump: listening on lab-media, link-type EN10MB (Ethernet)\n0 packets captured\n0 packets received by filter\n0 packets dropped by kernel\n")
	writeFile(t, filepath.Join(rc.Dir, "lab/tcpdump-version.txt"), "tcpdump version 4.99.5\nlibpcap version 1.10.5\n")
	if r, err := Evidence(s, d, rc, evidenceCall); err != nil || r.Captures != nil {
		t.Errorf("a run without the bridge's record: %v, %+v", err, r.Captures)
	}
	start := s.Start.Add(5 * time.Second)
	_, _, _, record := captureFiles(rc.Dir, lab.MediaBridge)
	writeFile(t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Argv":["sudo","tcpdump","--immediate-mode"]}`,
		start.Format(time.RFC3339Nano), start.Add(time.Minute).Format(time.RFC3339Nano), start.Add(61*time.Second).Format(time.RFC3339Nano)))
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || len(r.Captures) != 1 {
		t.Fatalf("captures: %v, %+v", err, r.Captures)
	}
	c := r.Captures[0]
	if c.Host != lab.HostRole || c.Netns != "host" || c.Interface != lab.MediaBridge || c.Tcpdump != "4.99.5" || !c.ImmediateMode ||
		c.Stop.Signal != "SIGINT" || c.KernelDrops == nil || c.PCAP != "bridge-pcap" || c.LinkType != "EN10MB" {
		t.Errorf("capture: %+v", c)
	}
	// No call shows, so the bridge is not ready, timed from the run's start.
	if h := r.CaptureHealth; len(h) != 1 || h[0].Capture != "bridge" || h[0].Ready.OK || !h[0].Ready.CallStartAt.Equal(r.Start) {
		t.Errorf("health %+v, want the bridge not ready from %s", h, r.Start)
	}
	// A run that a gate held back started no capture.
	s.Gates.NotStarted = []string{"precondition/image-id: relay-1 runs another image"}
	if r, err := Evidence(s, d, rc, evidenceCall); err != nil || r.Captures != nil {
		t.Errorf("a run held back: %v, %+v", err, r.Captures)
	}
}

// TestWriteRunJSONJudgesUnobserved checks that a run whose relay stop
// pidwatch did not see, as in T3 no-stop, has the judgment run.json needs.
func TestWriteRunJSONJudgesUnobserved(t *testing.T) {
	s, d, rc := evidenceRun(t)
	items := baseline.Items("g0b")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "T3" && it.Variant == "no-stop" })]
	rc.Item = &Item{Item: it, Purpose: "baseline", OracleSHA256: strings.Repeat("f", 64)}
	s.Item = rc.Item
	stop := runjson.Injection{ID: "stop", Kind: "stop-relay", Observer: "pidwatch", Host: lab.HostRole,
		Clock: "CLOCK_REALTIME@" + lab.HostRole, NotObservedReason: "relay-1 still ran when pidwatch was ended"}
	if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), []runjson.Injection{stop}); err != nil {
		t.Fatal(err)
	}
	why := "observation-requirement/injection-event: no stop seen"
	old := unobserved
	t.Cleanup(func() { unobserved = old })
	unobserved = func(in offline.Input, r runjson.Run) ([]judge.Judgment, error) {
		if in.Dir != rc.Dir || in.Item.CaseID != "T3" || len(r.Injections) != 1 {
			t.Errorf("judged %s, item %s, injections %+v", in.Dir, in.Item.CaseID, r.Injections)
		}
		return []judge.Judgment{{ID: "injection-preconditions-1", Direction: judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"},
			Kind: judge.InjectionPreconditions, Result: judge.InjectionInvalid, Reasons: []string{why},
			EvidenceFrom: s.Start, EvidenceTo: s.End}}, nil
	}
	err := labOps{d}.writeRunJSON(rc, s, evidenceCall)
	if err != nil && regexp.MustCompile(`need an injection-preconditions|outcome\.reasons|files`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, "analysis.json")); err != nil {
		t.Errorf("no analysis file: %v", err)
	}
}

// A formal run is an attempt of a case's plan in the lab, judged by its
// verdict.
func TestEvidenceFormal(t *testing.T) {
	s, d, rc := evidenceRun(t)
	plan, oracle := strings.Repeat("a", 64), strings.Repeat("b", 64)
	s.Item = &Item{Item: baseline.Item{CaseID: "M01", Declared: "pass"}, Purpose: "formal", Series: 1, Attempt: 2, PlanSHA256: plan, OracleSHA256: oracle,
		Netem: &lab.Netem{DelayMs: 150, JitterMs: 70}}
	s.CallEnd = s.End
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if r.Environment != "lab" || r.Purpose != "formal" || r.Role != "formal" || r.Series != 1 || r.Attempt != 2 ||
		r.PlanSHA256 != runjson.SHA256(plan) || r.OracleSHA256 != runjson.SHA256(oracle) || r.Outcome != nil {
		t.Errorf("formal run %s %s role %q series %d attempt %d plan %s oracle %s outcome %v", r.Environment, r.Purpose, r.Role,
			r.Series, r.Attempt, r.PlanSHA256, r.OracleSHA256, r.Outcome)
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^(environment|purpose|attempt|series|planSHA256|role|outcome|verdict)\b`).MatchString(err.Error()) {
		t.Errorf("formal run's identity does not validate:\n%v", err)
	}
	// Until path judge judges it, the run says it was not judged.
	if v := r.Verdict; v == nil || v.Value != "INVALID" || len(v.Reasons) != 1 || !strings.HasPrefix(string(v.Reasons[0]), "execution/not-judged: ") {
		t.Errorf("verdict %+v, want INVALID, not judged", v)
	}
	s.Gates.NotStarted = []string{"precondition/clocksource: tsc"}
	if r, _ = Evidence(s, d, rc, evidenceCall); r.Verdict == nil || r.Verdict.Value != "BLOCKED" || r.Verdict.Cause != "environment" || !slices.Equal(r.Verdict.Reasons, r.NotStarted) {
		t.Errorf("not started: verdict %+v, want BLOCKED by the environment for %q", r.Verdict, r.NotStarted)
	}
}

// On the G2 path the chart's Kamailio checks and gives the g2.cfg it runs.
func TestRecordBuildG2(t *testing.T) {
	rc := RunContext{RunID: "20261207T120000Z-ab12", Dir: t.TempDir()}
	var cfgErr, setsErr error
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case where == "" && cmd == "sudo -n -- tcpdump --version":
			return "tcpdump version 4.99.5\n", nil, true
		case where == "cp" && strings.HasSuffix(cmd, "exec -n kamailio deploy/kamailio -c kamailio -- kamailio -c -f /cfg/g2.cfg -M 16"):
			return "config file ok, exiting...\n", nil, true
		case where == "cp" && strings.HasSuffix(cmd, "exec -n kamailio deploy/kamailio -c kamailio -- cat /cfg/g2.cfg"):
			return "#!KAMAILIO g2\n", cfgErr, true
		case where == "cp" && strings.HasSuffix(cmd, "get setauthorities -o json"):
			return `{"items": []}`, setsErr, true
		case where != "" && (strings.HasPrefix(cmd, "sudo -n sha256sum --") || cmd == "sudo -n containerd config dump"):
			return "", nil, true
		}
		return "", nil, false
	}
	writeFile(t, filepath.Join(rc.Dir, "kamailio", "g0.cfg"), "")
	writeFile(t, filepath.Join(rc.Dir, "lab", "gates.json"), "{}")
	writeFile(t, filepath.Join(rc.Dir, "logs", "dravoip-g0b-kamailio.log"), "")
	writeFile(t, filepath.Join(rc.Dir, topologyFile), `{"Sets": {"ua-a": 9}}`)
	d := testDeps(t, f)
	d.G2 = true
	d.Topology.Relays = slices.Clone(d.Topology.Relays)
	d.Topology.Relays[0].NGPort = 16401
	if err := (labOps{d}).recordBuild(context.Background(), rc, true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, g0a.KamailioCheckLog)); err != nil || string(b) != "config file ok, exiting...\n" {
		t.Errorf("%s: %q, %v", g0a.KamailioCheckLog, b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "kamailio", "g2.cfg")); err != nil || string(b) != "#!KAMAILIO g2\n" {
		t.Errorf("kamailio/g2.cfg: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "kamailio/read-end.cfg")); err != nil || string(b) != "#!KAMAILIO g2\n" {
		t.Errorf("config at the end: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, g2Sets)); err != nil || string(b) != `{"items": []}` {
		t.Errorf("%s: %q, %v", g2Sets, b, err)
	}
	if got, _, err := ownTopology(rc.Dir); err != nil || !slices.Equal(got.Relays, d.Topology.Relays) {
		t.Errorf("own topology: relays %+v, %v; want the run's", got.Relays, err)
	}
	// A timed step of the call kept Kamailio's pick.
	if got, ok, err := runTopology(rc.Dir); !ok || err != nil || got.Sets["ua-a"] != 9 {
		t.Errorf("pick kept %v: sets %v, %v; want ua-a in set 9", ok, got.Sets, err)
	}
	setsErr = errors.New("no API server")
	if err := (labOps{d}).recordBuild(context.Background(), rc, true); !errors.Is(err, setsErr) {
		t.Errorf("recordBuild() without the SetAuthorities = %v, want %v", err, setsErr)
	}
	setsErr = nil
	own := filepath.Join(rc.Dir, ownTopologyFile)
	// A run whose g2.cfg cannot be read is still known as a G2 run.
	cfgErr = errors.New("no Pod")
	if err := os.Remove(own); err != nil {
		t.Fatal(err)
	}
	if err := (labOps{d}).recordBuild(context.Background(), rc, true); !errors.Is(err, cfgErr) {
		t.Errorf("recordBuild() = %v, want %v", err, cfgErr)
	}
	if _, g2, err := ownTopology(rc.Dir); !g2 || err != nil {
		t.Errorf("own topology without g2.cfg: %v, %v", g2, err)
	}
	cfgErr = nil
	if err := errors.Join(os.Remove(own), os.Mkdir(own, 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := (labOps{d}).recordBuild(context.Background(), rc, true); err == nil {
		t.Error("recordBuild() that cannot write its topology: no error")
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "kamailio-cp") }) {
		t.Errorf("asked kube-system/kamailio-cp on the G2 path: %q", f.calls)
	}
}

// writeG2Kamailio writes what a G2 run keeps in dir of the chart's Kamailio:
// its g2.cfg, which it returns, as at the start and the end, and its sets.
func writeG2Kamailio(t *testing.T, dir string) string {
	t.Helper()
	cfg := strings.TrimSuffix(string(kamailio.G2), "\n")
	for _, name := range []string{g0a.G2Cfg, kamailioReadFile("start"), kamailioReadFile("end")} {
		writeFile(t, filepath.Join(dir, name), cfg)
	}
	writeFile(t, filepath.Join(dir, g2Sets), `{"items": []}`)
	return cfg
}

// A G2 run records the chart's g2.cfg and the SetAuthorities as its
// Kamailio's config, and its settings from g2.cfg.
func TestEvidenceG2Kamailio(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.G2 = true
	for _, name := range []string{"g0.cfg", "g0-sets.cfg", "g0-variant.cfg"} {
		if err := os.Remove(filepath.Join(rc.Dir, "kamailio", name)); err != nil {
			t.Fatal(err)
		}
	}
	cfg := writeG2Kamailio(t, rc.Dir)
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	k := r.Kamailio
	if k == nil {
		t.Fatal("no kamailio record")
	}
	if want := runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(cfg)))); k.CfgSHA256 != want {
		t.Errorf("cfgSHA256 %s, want g2.cfg's %s", k.CfgSHA256, want)
	}
	if want := runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(`{"items": []}`)))); k.SetsSHA256 != want {
		t.Errorf("setsSHA256 %s, want the SetAuthorities' %s", k.SetsSHA256, want)
	}
	// g2.cfg sets ping_interval 0; G0's default is 60.
	if k.Modparams["rtpengine.ping_interval"] != "0" || len(k.CfgReads) != 4 || !strings.Contains(k.CfgReads[0].Reason, g0a.G2Cfg) {
		t.Errorf("modparams %v, reads %+v; want g2.cfg's", k.Modparams, k.CfgReads)
	}
	if slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "kamailio-variant" }) {
		t.Errorf("files %+v name G0's variant config", r.Files)
	}
}

// A call that a helm step crosses has the older chart's g2.cfg on one side
// and this build's on the other, or keeps the first when the step did not
// run, and run.json names both.
func TestEvidenceG2CfgChange(t *testing.T) {
	s, d, rc := evidenceRun(t)
	d.G2 = true
	build := writeG2Kamailio(t, rc.Dir)
	older := build + "\n# older"
	file := filepath.Join(t.TempDir(), "g2.cfg")
	writeFile(t, file, older+"\n")
	const ok = "config file ok, exiting...\n"
	for _, tc := range []struct {
		name                  string
		from, to              string
		start, end, kept, log string // kept is g2.cfg
		want                  string // in the error
	}{
		{"an upgrade", file, "", older, build, build, ok, ""},
		{"a rollback", "", file, build, older, older, ok, ""},
		{"an upgrade, the first or the second, that did not run", file, "", older, older, older, ok, ""},
		{"a rollback that did not run", "", file, build, build, build, ok, ""},
		{"no step told of", "", "", older, build, build, ok, "did not have the run's config"},
		{"an upgrade from another config", file, "", older + "x", build, build, ok, "read-start.cfg: not the g2.cfg"},
		{"an upgrade to another config", file, "", older, build + "x", build + "x", ok, "read-end.cfg: not the g2.cfg"},
		{"a second upgrade after a rollback that changed nothing", file, "", build, build, build, ok, "read-start.cfg: not the g2.cfg"},
		{"another g2.cfg kept than at the end", file, "", older, build, older, ok, "kamailio/g2.cfg: not the g2.cfg at the end"},
		{"a rollback the wrong way round", "", file, older, build, build, ok, "read-start.cfg: not the g2.cfg"},
		{"no kamailio -c at the start", file, "", older, build, build, "ERROR: bad config file\n", g0a.KamailioStartCheckLog},
		{"no older g2.cfg", file + "x", "", older, build, build, ok, "no such file"},
	} {
		rc.G2CfgFrom, rc.G2CfgTo = tc.from, tc.to
		for name, content := range map[string]string{g0a.G2StartCfg: tc.start, kamailioReadFile("end"): tc.end, g0a.G2Cfg: tc.kept, g0a.KamailioStartCheckLog: tc.log} {
			writeFile(t, filepath.Join(rc.Dir, name), content)
		}
		r, err := Evidence(s, d, rc, evidenceCall)
		if tc.want != "" {
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			}
			continue
		}
		if err != nil || r.Kamailio == nil || len(r.Kamailio.CfgReads) != 4 {
			t.Errorf("%s: %+v, %v; want 4 reads", tc.name, r.Kamailio, err)
			continue
		}
		if k := r.Kamailio; k.CfgSHA256 != runjson.SHA256(sha([]byte(tc.end))) ||
			!strings.Contains(k.CfgReads[0].Reason, g0a.G2StartCfg+" sha256 "+sha([]byte(tc.start))) || !strings.Contains(k.CfgReads[0].Reason, g0a.KamailioStartCheckLog) ||
			!strings.Contains(k.CfgReads[3].Reason, g0a.G2Cfg+" sha256 "+sha([]byte(tc.end))) || !strings.Contains(k.CfgReads[3].Reason, g0a.KamailioCheckLog) {
			t.Errorf("%s: %+v, want the config of each side", tc.name, k)
		}
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return string(f.Path) == g0a.KamailioStartCheckLog }) {
			t.Errorf("%s: run.json does not list %s", tc.name, g0a.KamailioStartCheckLog)
		}
	}
}

// run.json records each relay VM's capture of lo, with its health by the
// call Kamailio's tap saw: ready if tcpdump listened before the INVITE.
func TestRelayCaptures(t *testing.T) {
	dir := g2RunDir(t)
	b, err := os.ReadFile(g2SIPNG)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "capture", "tap-lm-cp.pcap"), string(b))
	invite := time.Date(2026, 12, 17, 4, 34, 37, 145523000, time.UTC)
	for vm, start := range map[string]time.Time{"worker-a": invite.Add(-time.Second), "worker-b": invite.Add(time.Millisecond)} {
		pcap, stderr, exit, record := relayFiles(dir, vm)
		end := start.Add(time.Minute)
		writeFile(t, pcap, string(emptyPCAP))
		if vm == "worker-a" {
			// Its pcap dates the last packet 5 ms after the capture's end,
			// though the packet reached the host 2 ms before the end.
			writeFile(t, pcap, string(pcapAt(t, end.Add(5*time.Millisecond))))
		}
		writeFile(t, stderr, "tcpdump: listening on lo, link-type EN10MB (Ethernet)\n1 packet captured\n0 packets dropped by kernel\n")
		writeFile(t, exit, "0\n")
		writeFile(t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Tcpdump":"4.99.5","Libpcap":"1.10.5","Argv":["sh","-c","tcpdump --immediate-mode"],`+
			`"Filter":"tcp port 26450","Interface":%q,"LastWriteAt":%q}`, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano),
			map[string]string{"worker-a": "lo", "worker-b": "any"}[vm], end.Add(-2*time.Millisecond).Format(time.RFC3339Nano)))
	}
	r := runjson.Run{Directions: []runjson.Direction{{CallID: "c1"}}}
	if err := relayCaptures(&r, dir, lab.G0b(), g2Topology(), m01, nil); err != nil {
		t.Fatal(err)
	}
	// worker-b's pcap has no packet after the BYE and it listened late.
	if got := r.Directions[0].Loss.EndToEnd.CaptureIncomplete; !slices.Equal(got, []runjson.ID{"relay-worker-b"}) {
		t.Errorf("captureIncomplete %q, want worker-b's capture", got)
	}
	var got []string
	for _, c := range r.Captures {
		last := "none"
		if c.LastPacketAt != nil {
			last = c.End.Sub(*c.LastPacketAt).String() + " before the end"
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s %s %s %s %v %q %s %s %s", c.ID, c.Host, c.Netns, c.Interface, c.PCAP, c.StderrFile, c.Tcpdump, c.Libpcap,
			c.ImmediateMode, c.Filter, c.FilterSHA256[:8], c.FilterValidation, last))
	}
	for _, h := range r.CaptureHealth {
		got = append(got, fmt.Sprintf("%s %s ready %v", h.Capture, h.Expect, h.Ready.OK))
	}
	want := []string{`relay-worker-a worker-a host lo relay-worker-a-pcap relay-worker-a-stderr 4.99.5 1.10.5 true "tcp port 26450" 3d7a32f1 relay-worker-a-filter-validation 2ms before the end`,
		`relay-worker-b worker-b host any relay-worker-b-pcap relay-worker-b-stderr 4.99.5 1.10.5 true "tcp port 26450" 3d7a32f1 relay-worker-b-filter-validation none`,
		"relay-worker-a ng-backend ready true", "relay-worker-b relay-vm ready false"}
	if !slices.Equal(got, want) {
		t.Errorf("run.json\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// NG01 finds each node's pcap and filter check in the run's files, by
	// the IDs the capture names, at their paths in the run directory.
	for _, vm := range []string{"worker-a", "worker-b"} {
		writeFile(t, relayFilterFile(dir, vm), "checked\n")
	}
	files, err := listFiles(dir, evidenceFiles(RunContext{}, m01, true))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.Captures {
		for _, id := range []runjson.ID{c.PCAP, c.FilterValidation} {
			i := slices.IndexFunc(files, func(f runjson.File) bool { return f.ID == id })
			if i < 0 {
				t.Errorf("%s: %s is not in the files", c.Host, id)
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, string(files[i].Path))); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
	// Without Kamailio's tap there is no call to judge them by: the
	// captures stay, with health that is not ready, timed from the run's
	// start.
	if err := os.Remove(filepath.Join(dir, "capture", "tap-lm-cp.pcap")); err != nil {
		t.Fatal(err)
	}
	r = runjson.Run{Start: invite.Add(-time.Minute)}
	err = relayCaptures(&r, dir, lab.G0b(), g2Topology(), m01, nil)
	if err != nil || len(r.Captures) != 2 || len(r.CaptureHealth) != 2 || slices.ContainsFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool {
		return h.Ready.OK || !h.Ready.CallStartAt.Equal(r.Start) || h.Expect == ""
	}) {
		t.Errorf("no tap: %d captures, health %+v, %v; want two, not ready from the run's start", len(r.Captures), r.CaptureHealth, err)
	}
}

// A capture of the NG connection carries neither SIP nor RTP.
func TestRelayHealth(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	p := g0a.Point{Start: t0, Connect: t0.Add(10 * time.Millisecond), End: t0.Add(2 * time.Second)}
	cp := tapsAt(t0)[1]
	h := relayHealth(cp, p)
	if !h.Ready.OK || h.Expect != "ng-backend" || h.Ready.CarriesSIP || h.Ready.RTPBothWays || !h.Whole() {
		t.Errorf("health %+v; want ready and whole, ng-backend", h)
	}
	cp.Start = t0.Add(time.Millisecond)
	if h := relayHealth(cp, p); h.Ready.OK || h.Whole() {
		t.Errorf("listening after the INVITE: health %+v; want not ready", h)
	}
}

// worker-b's probes are evidence of a G2 stop on worker-a, which leaves
// worker-b out of the clock set.
func TestEvidenceProbeFiles(t *testing.T) {
	rc := RunContext{Sets: Sets{Clock: []string{"ua-1", "ua-2", "worker-a"}, Probe: []string{"ua-1", "ua-2", "worker-a", "worker-b"}}}
	var probes []string
	for _, f := range evidenceFiles(rc, m01, true) {
		if f.kind == "clock-probes" {
			probes = append(probes, f.path)
		}
	}
	want := []string{"clock/probe-ua-1.txt", "clock/probe-ua-2.txt", "clock/probe-worker-a.txt", "clock/probe-worker-b.txt"}
	if !slices.Equal(probes, want) {
		t.Errorf("probe files %q, want %q", probes, want)
	}
}

func TestEvidenceRelayFiles(t *testing.T) {
	for _, want := range []fileEntry{{"relay-worker-a-pcap", "pcap", "capture/relay-worker-a.pcap"},
		{"relay-worker-a-filter-validation", "filter-validation", "capture/relay-worker-a-filter.txt"}} {
		for _, g2 := range []bool{false, true} {
			if got := slices.Contains(evidenceFiles(RunContext{}, m01, g2), want); got != g2 {
				t.Errorf("G2 %v: %s listed %v", g2, want.id, got)
			}
		}
	}
}

// pcapAt is a pcap of one frame captured at at.
func pcapAt(t *testing.T, at time.Time) []byte {
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	frame := make([]byte, 60)
	err := w.WriteFileHeader(65535, layers.LinkTypeEthernet)
	if err == nil {
		err = w.WritePacket(gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(frame), Length: len(frame)}, frame)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
