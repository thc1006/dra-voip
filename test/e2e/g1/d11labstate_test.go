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

package g1

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// labFiles are a step's files as d11.sh saves them on a lab host with
// br_netfilter loaded and every setting at 0.
func labFiles() map[string]string {
	link := func(name string) string {
		return `[{"ifname":"` + name + `","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":0,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	}
	return map[string]string{
		"at.txt":                "2026-12-10T14:39:01.123456789Z\n",
		"host-state-sha256.txt": strings.Repeat("e", 64) + "\n",
		"lab-commit.txt":        strings.Repeat("2", 64) + "\n",
		"kernel-release.txt":    "6.12.57+deb13-amd64\n",
		"libvirt-version.txt":   "11.3.0\n",
		"qemu-version.txt":      "10.0.2\n",
		"cpu-model.txt":         "AMD EPYC 7763 64-Core Processor\n",
		"lsmod.txt":             "Module Size Used by\nbr_netfilter 32768 0\nbridge 421888 1 br_netfilter\n",
		"bridge-nf-call.txt":    "bridge-nf-call-iptables 0\nbridge-nf-call-ip6tables 0\nbridge-nf-call-arptables 0\n",
		"link-lab-media.json":   link("lab-media"),
		"link-lab-mgmt.json":    link("lab-mgmt"),
		"bridge-ruleset.json":   `{"nftables":[{"metainfo":{"json_schema_version":1}},{"table":{"family":"bridge","name":"dravoip_lab","handle":75}}]}`,
	}
}

func readLab(t *testing.T, files map[string]string) (LabState, error) {
	t.Helper()
	return ReadLabState(func(name string) ([]byte, error) {
		if s, ok := files[name]; ok {
			return []byte(s), nil
		}
		return nil, fs.ErrNotExist
	})
}

func TestD11Lab(t *testing.T) {
	before, err := readLab(t, labFiles())
	if err != nil {
		t.Fatal(err)
	}
	if !before.Bridge.BrNetfilterLoaded || before.Bridge.Global == nil || string(before.Commit) != strings.Repeat("2", 64) || before.At.Nanosecond() != 123456789 {
		t.Errorf("before: %+v", before)
	}
	l := D11Lab(before, before)
	if l.NFTRuleset != "nft-ruleset" || string(l.HostStateSHA256) != strings.Repeat("e", 64) || l.NetemCalibration != "" || l.TCQdisc != "" {
		t.Errorf("lab: %+v", l)
	}
	bn := l.BridgeNetfilter
	if !bn.Before.OK || bn.After == nil || !bn.After.OK || bn.Changed || bn.Before.File != "bridge-netfilter-before" || bn.After.File != "bridge-netfilter-after" {
		t.Errorf("bridge netfilter: %+v, after %+v", bn, bn.After)
	}

	files := labFiles()
	files["bridge-nf-call.txt"] = "bridge-nf-call-iptables 1\nbridge-nf-call-ip6tables 0\nbridge-nf-call-arptables 0\n"
	after, err := readLab(t, files)
	if err != nil {
		t.Fatal(err)
	}
	if bn := D11Lab(before, after).BridgeNetfilter; !bn.Before.OK || bn.After.OK || !bn.Changed {
		t.Errorf("iptables on after the run: %+v, after %+v", bn, bn.After)
	}

	// Without br_netfilter, d11.sh finds no settings to save.
	files = labFiles()
	files["lsmod.txt"], files["bridge-nf-call.txt"] = "Module Size Used by\nbridge 421888 0\n", ""
	unloaded, err := readLab(t, files)
	if err != nil {
		t.Fatal(err)
	}
	if bn := D11Lab(unloaded, unloaded).BridgeNetfilter; !bn.Before.OK || bn.Before.Global != nil || bn.Before.BrNetfilterLoaded {
		t.Errorf("without br_netfilter: %+v", bn.Before)
	}
}

func TestReadLabStateFails(t *testing.T) {
	for name := range labFiles() {
		files := maps.Clone(labFiles())
		delete(files, name)
		if _, err := readLab(t, files); err == nil {
			t.Errorf("without %s: no error", name)
		}
	}
	for _, name := range []string{"host-state-sha256.txt", "lab-commit.txt", "lsmod.txt", "kernel-release.txt", "libvirt-version.txt", "qemu-version.txt", "cpu-model.txt"} {
		files := labFiles()
		files[name] = "\n"
		if _, err := readLab(t, files); err == nil {
			t.Errorf("an empty %s: no error", name)
		}
	}
	files := labFiles()
	files["link-lab-mgmt.json"] = `[{"ifname":"lab-mgmt","linkinfo":{"info_kind":"veth"}}]`
	if _, err := readLab(t, files); err == nil {
		t.Error("a veth for lab-mgmt: no error")
	}
}

// TestRecordLab checks that RecordLab takes the host state's hash, the lab
// commit, the kernel and the platform from the step before the variant, and
// gives a variant no lab block when a step's state is missing.
func TestRecordLab(t *testing.T) {
	dir := t.TempDir()
	for _, step := range []string{"before", "after"} {
		files := labFiles()
		files["qdiscs.txt"] = "qdisc noqueue 0: dev lab-media root refcnt 2\n"
		files["nft-ruleset.txt"] = "table bridge dravoip_lab {\n}\n"
		if step == "after" {
			files["host-state-sha256.txt"], files["lab-commit.txt"] = strings.Repeat("f", 64)+"\n", strings.Repeat("3", 64)+"\n"
			files["kernel-release.txt"], files["libvirt-version.txt"] = "6.12.58+deb13-amd64\n", "11.4.0\n"
			files["qemu-version.txt"], files["cpu-model.txt"] = "10.1.0\n", "AMD EPYC 9654 96-Core Processor\n"
		}
		for name, s := range files {
			path := filepath.Join(dir, "raw", "lab", step, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(s), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
	}
	var r VariantRun
	if err := RecordLab(&r, dir); err != nil || r.Lab == nil || len(r.Files) != 5 {
		t.Fatalf("RecordLab = %v, lab %+v, files %+v; want a lab block and 5 files", err, r.Lab, r.Files)
	}
	if string(r.Lab.HostStateSHA256) != strings.Repeat("e", 64) || string(r.Commits.Lab) != strings.Repeat("2", 64) {
		t.Errorf("host state %s, lab commit %s; want those of the step before", r.Lab.HostStateSHA256, r.Commits.Lab)
	}
	if want := []runjson.Kernel{{Host: "lab-host", Role: "lab-host", Release: "6.12.57+deb13-amd64"}}; !slices.Equal(r.Build.Kernels, want) {
		t.Errorf("kernels: got %+v, want %+v", r.Build.Kernels, want)
	}
	if want := (runjson.Platform{Libvirt: "11.3.0", QEMU: "10.0.2", CPUModel: "AMD EPYC 7763 64-Core Processor"}); r.Build.Platform == nil || *r.Build.Platform != want {
		t.Errorf("platform: got %+v, want %+v", r.Build.Platform, want)
	}
	if err := os.Remove(filepath.Join(dir, "raw", "lab", "after", "at.txt")); err != nil {
		t.Fatal(err)
	}
	r = VariantRun{}
	if err := RecordLab(&r, dir); err == nil || r.Lab != nil {
		t.Errorf("RecordLab without after/at.txt = %v, lab %+v; want an error and no lab block", err, r.Lab)
	}
}

// ranOnFiles are the files d11.sh saves in raw for RecordRanOn, of a
// register-early run, whose dra-voip-node Pods run the faults build.
func ranOnFiles() map[string]string {
	pod := func(name, app, tag, image string) string {
		return `{"kind":"Pod","metadata":{"name":"` + name + `","labels":{"app.kubernetes.io/name":"` + app + `"}},
		 "spec":{"containers":[{"name":"c","args":["--witness-source=none"]}]},
		 "status":{"phase":"Running","containerStatuses":[{"name":"c","image":"` + tag + `","imageID":"` + image + `"}]}}`
	}
	check := func(process string) string {
		return `dravoip-event {"seq":1,"process":"` + process + `","kind":"self-check","data":{"failed":null,"netnsMode":"ioctl","warnings":null}}` + "\n"
	}
	// image is crictl inspecti's output for the image tag.
	image := func(id, tag, version, commit string) string {
		return fmt.Sprintf(`{"status":{"id":"sha256:%s","repoTags":["localhost/dra-voip/%s"]},"info":{"imageSpec":{"config":{"Labels":`+
			`{"dra-voip.upstream.version":%q,"dra-voip.upstream.commit":%q}}}}}`+"\n", id, tag, version, commit)
	}
	faults := "localhost/dra-voip/dra-voip-node:faults"
	snapshot := `{"kind":"List","items":[` + pod("node-a", "dra-voip-node", faults, "localhost/dra-voip/dra-voip-node@sha256:dd") + `,` +
		pod("node-b", "dra-voip-node", faults, "localhost/dra-voip/dra-voip-node@sha256:dd") + `,` +
		pod("controller", "voip-controller", "localhost/dra-voip/voip-controller:93b4", "localhost/dra-voip/voip-controller@sha256:cc") + `,
		{"kind":"Pod","metadata":{"name":"kamailio"},"status":{"phase":"Running","containerStatuses":[{"name":"postgres",
		 "image":"localhost/dra-voip/postgres:17","imageID":"localhost/dra-voip/postgres@sha256:ff"}]}},
		{"kind":"Pod","metadata":{"name":"relay-1"},"status":{"phase":"Running","containerStatuses":[{"name":"rtpengine",
		 "image":"localhost/dra-voip/rtpengine:mr26.0.1.33","imageID":"localhost/dra-voip/rtpengine@sha256:ee"}]}},
		{"kind":"Pod","metadata":{"name":"proxy"},"status":{"phase":"Running",
		 "containerStatuses":[{"name":"c","image":"x","imageID":"registry.k8s.io/kube-proxy@sha256:ee"}]}}]}`
	return map[string]string{
		"images.env": "NODE=localhost/dra-voip/dra-voip-node:93b4\nNODE_FAULTS=localhost/dra-voip/dra-voip-node:faults\nPOSTGRES=localhost/dra-voip/postgres:17\n",
		"images-worker-a.txt": "localhost/dra-voip/dra-voip-node:93b4 sha256:aa\nlocalhost/dra-voip/dra-voip-node:faults sha256:dd\n" +
			"localhost/dra-voip/voip-controller:93b4 sha256:cc\nlocalhost/dra-voip/rtpengine:mr26.0.1.33 sha256:ee\n" +
			"localhost/dra-voip/postgres:17 sha256:ff\n",
		"images-worker-a.json": image("d0", "dra-voip-node:faults", "93b4", "aa") + image("e0", "rtpengine:mr26.0.1.33", "mr26.0.1.33", "bb") +
			image("c0", "voip-controller:93b4", "93b4", "aa") + image("f0", "postgres:17", "", ""),
		"before/snapshot.json": snapshot,
		"after/snapshot.json":  snapshot,
		"cluster.json": `{"server":{"gitVersion":"v1.37.4"},"serviceNodePortRange":"30000-32767","nodeImage":{"notApplicable":"kubeadm on the lab VMs"},
		 "nodes":[{"name":"cp","controlPlane":true,"nodeInfo":{"kernelVersion":"6.12.88","containerRuntimeVersion":"containerd://2.1.4"}},
		  {"name":"worker-a","nodeInfo":{"kernelVersion":"6.12.88","containerRuntimeVersion":"containerd://2.1.4"}},
		  {"name":"worker-b","nodeInfo":{"kernelVersion":"6.12.88","containerRuntimeVersion":"containerd://2.1.4"}}]}`,
		"before/dra-voip-node.log":         check("P1") + `dravoip-event {"seq":2,"process":"P1","kind":"register"}` + "\n",
		"after/dra-voip-node-previous.log": check("P2"),
		"after/dra-voip-node.log":          check("P3"),
		"after/dra-voip-node-worker-b.log": "2026/12/12 07:00:00 INFO self check\n" + check("P4"),
		"containerd-worker-a.txt":          "dep\ttags.cncf.io/container-device-interface\tv1.1.0\n",
		"containerd-worker-b.txt":          "dep\ttags.cncf.io/container-device-interface\tv1.1.0\th1:abc=\n",
		"before/cdi-specs.json":            "",
		"before/boot-id.txt":               "0b0c54f6-0000-4000-8000-000000000001\n",
		"after/boot-id.txt":                "0b0c54f6-0000-4000-8000-000000000002\n",
		"after/cdi-specs.json":             `{"cdiVersion":"0.3.0","kind":"dra.voip/endpoint"}`,
	}
}

func TestRecordRanOn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "register-early")
	files := ranOnFiles()
	for name, s := range files {
		path := filepath.Join(dir, "raw", name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(s), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	var r VariantRun
	if err := RecordRanOn(&r, dir); err != nil {
		t.Fatal(err)
	}
	faults := "localhost/dra-voip/dra-voip-node@sha256:dd"
	head := runjson.Upstream{Version: "93b4", Commit: "aa"}
	want := []runjson.Image{{Name: "dra-voip-node", Ref: faults, ID: "sha256:d0", Upstream: head},
		{Name: "voip-controller", Ref: "localhost/dra-voip/voip-controller@sha256:cc", ID: "sha256:c0", Upstream: head},
		{Name: "postgres", Ref: "localhost/dra-voip/postgres@sha256:ff", ID: "sha256:f0"},
		{Name: "rtpengine", Ref: "localhost/dra-voip/rtpengine@sha256:ee", ID: "sha256:e0", Upstream: runjson.Upstream{Version: "mr26.0.1.33", Commit: "bb"}}}
	if !slices.EqualFunc(r.Build.Images, want, func(a, b runjson.Image) bool {
		return a.Name == b.Name && a.Ref == b.Ref && a.ID == b.ID && a.Upstream == b.Upstream
	}) {
		t.Errorf("images: got %+v, want %+v", r.Build.Images, want)
	}
	if !slices.Equal(r.DRAVoIP.TestBuilds, []string{faults}) {
		t.Errorf("test builds: got %q, want %q", r.DRAVoIP.TestBuilds, faults)
	}
	if got := r.DRAVoIP.WitnessSource; len(got) != 2 || !slices.Equal(got["dra-voip-node"], []string{"none"}) || !slices.Equal(got["voip-controller"], []string{"none"}) {
		t.Errorf("witness sources: got %v, want none of dra-voip-node and voip-controller", got)
	}
	var cluster struct{ Nodes []struct{ Name string } }
	if err := json.Unmarshal(r.Cluster, &cluster); err != nil || len(cluster.Nodes) != 3 {
		t.Errorf("cluster: got %s (%v), want the three nodes of cluster.json", r.Cluster, err)
	}
	var checks []string
	for _, c := range r.DRAVoIP.SelfChecks {
		checks = append(checks, c.Node+" "+c.Process)
	}
	if want := []string{"worker-a P1", "worker-a P2", "worker-a P3", "worker-b P4"}; !slices.Equal(checks, want) {
		t.Errorf("self-checks: got %q, want %q", checks, want)
	}
	if want := map[string]string{"worker-a": "v1.1.0", "worker-b": "v1.1.0"}; !maps.Equal(r.CDI.Containerd, want) ||
		!slices.Equal(r.CDI.SpecVersions, []string{"0.3.0"}) {
		t.Errorf("cdi: got %+v, want %v and spec version 0.3.0", r.CDI, want)
	}
	if len(r.Files) != 13 {
		t.Errorf("files: got %+v, want the thirteen files read but cluster.json and boot-id.txt", r.Files)
	}
	boots := [2]string{"0b0c54f6-0000-4000-8000-000000000001", "0b0c54f6-0000-4000-8000-000000000002"}
	if got := r.BootIDs["worker-a"]; got != boots {
		t.Errorf("worker-a's boot IDs: got %q, want %q", got, boots)
	}
	if err := os.Remove(filepath.Join(dir, "raw", "after", "boot-id.txt")); err != nil {
		t.Fatal(err)
	}
	r, boots[1] = VariantRun{}, ""
	if err := RecordRanOn(&r, dir); err != nil || r.BootIDs["worker-a"] != boots {
		t.Errorf("without after/boot-id.txt: boot IDs %q (%v), want %q", r.BootIDs["worker-a"], err, boots)
	}
	const node, previous = "after/dra-voip-node.log", "after/dra-voip-node-previous.log"
	for _, c := range []struct {
		name, data string // "" for no file
		want       string // the processes with a self-check
	}{
		{previous, files[previous] + `dravoip-event {"seq":2,"pro`, "P1 P2 P3 P4"},
		{previous, files[previous][:40], "P1 P3 P4"},
		{previous, "", "P1 P3 P4"},
		{node, files[node][:40], "P1 P2 P4"},
	} {
		path := filepath.Join(dir, "raw", c.name)
		err := os.Remove(path)
		if c.data != "" {
			err = errors.Join(err, os.WriteFile(path, []byte(c.data), 0o644))
		}
		if err != nil {
			t.Fatal(err)
		}
		var r VariantRun
		err = RecordRanOn(&r, dir)
		var got []string
		for _, s := range r.DRAVoIP.SelfChecks {
			got = append(got, s.Process)
		}
		if strings.Join(got, " ") != c.want || err == nil || !strings.Contains(err.Error(), filepath.Base(c.name)) {
			t.Errorf("%s of %d bytes: self-checks of %q (%v), want %s and an error naming it", c.name, len(c.data), got, err, c.want)
		}
		if err := os.WriteFile(path, []byte(files[c.name]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ file, old, new, image string }{
		{"images-worker-a.json", `"dra-voip.upstream.commit":"bb"`, `"x":"y"`, "rtpengine@sha256:ee"},
		{"images-worker-a.json", `"dra-voip.upstream.version":"mr26.0.1.33"`, `"x":"y"`, "rtpengine@sha256:ee"},
		// images.env's POSTGRES then has another digest than the Pod's image.
		{"images-worker-a.txt", "postgres:17 sha256:ff", "postgres:17 sha256:ab\nlocalhost/dra-voip/postgres:18 sha256:ff", "postgres@sha256:ff"},
	} {
		path := filepath.Join(dir, "raw", c.file)
		if err := os.WriteFile(path, []byte(strings.Replace(files[c.file], c.old, c.new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := RecordRanOn(&VariantRun{}, dir); err == nil || !strings.Contains(err.Error(), c.image+" has no upstream") {
			t.Errorf("%s with %s for %s: err = %v, want one naming %s", c.file, c.new, c.old, err, c.image)
		}
		if err := os.WriteFile(path, []byte(files[c.file]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		purpose runjson.Purpose
		tag     string // the image of commit cc, none if empty
		want    string
	}{
		{"formal", "", ""},
		{"formal", "dra-voip-node:faults", "dra-voip-node@sha256:dd is of commit"},
		{"formal", "voip-controller:93b4", "voip-controller@sha256:cc is of commit"},
		{"check", "voip-controller:93b4", ""},
	} {
		var images strings.Builder
		for l := range strings.Lines(files["images-worker-a.json"]) {
			if c.tag != "" && strings.Contains(l, c.tag) {
				l = strings.Replace(l, `commit":"aa"`, `commit":"cc"`, 1)
			}
			images.WriteString(l)
		}
		if err := os.WriteFile(filepath.Join(dir, "raw", "images-worker-a.json"), []byte(images.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		r := VariantRun{Run: runjson.Run{Purpose: c.purpose, Commits: runjson.Commits{Test: "aa"}}}
		if err := RecordRanOn(&r, dir); (err != nil) != (c.want != "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s run at commit aa with %q of commit cc: err = %v, want %q", c.purpose, c.tag, err, c.want)
		}
	}
	if err := os.Remove(filepath.Join(dir, "raw", "after", "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	if err := RecordRanOn(&VariantRun{}, dir); err == nil {
		t.Error("RecordRanOn without after/snapshot.json succeeded")
	}
}

func TestFormalImages(t *testing.T) {
	head := strings.Repeat("3", 64)
	rec := func(commit string) []byte {
		return []byte(`{"image":"x","upstream":{"version":"v","commit":"` + commit + `"}}`)
	}
	info := func(commit string) []byte {
		return []byte("x: go1.26.11\n\tpath\tgithub.com/thc1006/dra-voip/cmd/dra-voip-node\n\tbuild\t-tags=dravoip_faults\n\tbuild\t-trimpath=true\n" +
			"\tbuild\tvcs=git\n\tbuild\tvcs.revision=" + commit + "\n\tbuild\tvcs.modified=false\n")
	}
	good := func() map[string][]byte {
		return map[string][]byte{"dra-voip-node.json": rec(head), "voip-controller.json": rec(head), "voip-relay.json": rec(head),
			"dra-voip-node-faults.buildinfo": info(head)}
	}
	if err := FormalImages(good(), head, StageImages); err != nil {
		t.Errorf("images of HEAD: %v", err)
	}
	if err := FormalImages(good(), head, append(slices.Clone(StageImages), "voip-kamailio-executor.json")); err == nil {
		t.Error("a stage without the executor's record: no error, with the executor named")
	}
	for name, change := range map[string]func(map[string][]byte){
		"a relay of another commit": func(m map[string][]byte) { m["voip-relay.json"] = rec(strings.Repeat("4", 64)) },
		"no controller record":      func(m map[string][]byte) { delete(m, "voip-controller.json") },
		"a node record not JSON":    func(m map[string][]byte) { m["dra-voip-node.json"] = []byte("x") },
		"faults of another commit":  func(m map[string][]byte) { m["dra-voip-node-faults.buildinfo"] = info(strings.Repeat("4", 64)) },
		"faults from a dirty tree": func(m map[string][]byte) {
			m["dra-voip-node-faults.buildinfo"] = []byte(strings.Replace(string(info(head)), "modified=false", "modified=true", 1))
		},
		"faults without the tag": func(m map[string][]byte) {
			m["dra-voip-node-faults.buildinfo"] = []byte(strings.Replace(string(info(head)), "\tbuild\t-tags=dravoip_faults\n", "", 1))
		},
	} {
		m := good()
		change(m)
		if err := FormalImages(m, head, StageImages); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
