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

package plan

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/files"
)

// A cut of containerd v2.3.4's config dump on a kind node.
const dump = `[plugins]
  [plugins.'io.containerd.cri.v1.runtime']
    enable_cdi = true
    cdi_spec_dirs = ['/etc/cdi', '/var/run/cdi']
        [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
          SystemdCgroup = true
        [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.test-handler.options]
          SystemdCgroup = false
`

func TestParseContainerd(t *testing.T) {
	c := parseContainerd(dump)
	if !c.EnableCDI || !c.SystemdCgroup || !slices.Equal(c.CDISpecDirs, []string{"/etc/cdi", files.CDIDir}) {
		t.Errorf("%+v", c)
	}
	if c := parseContainerd(strings.Replace(dump, "enable_cdi = true", "enable_cdi = false", 1)); c.EnableCDI {
		t.Errorf("off: %+v", c)
	}
	// Another runtime's SystemdCgroup, or one of another table, is not runc's.
	other := strings.NewReplacer("SystemdCgroup = true", "SystemdCgroup = false", "SystemdCgroup = false", "SystemdCgroup = true").Replace(dump)
	if c := parseContainerd(other); c.SystemdCgroup {
		t.Errorf("runc's off: %+v", c)
	}
}

func TestKubeletVerbosity(t *testing.T) {
	log := `I1206 server.go:257] "Effective KubeletConfiguration" config=<
        logging:
          verbosity: 2
 >
I1206 server.go:257] "Effective KubeletConfiguration" config=<
        address: 0.0.0.0
        logging:
          flushFrequency: 5s
          verbosity: 4
 >
I1206 later line verbosity: 9
`
	if got := kubeletVerbosity(log); got != "4" {
		t.Errorf("got %q, want the last configuration's 4", got)
	}
	if got := kubeletVerbosity("no configuration"); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestPreflightRuntimeItems(t *testing.T) {
	bad := goodHost
	bad.Containerd = ContainerdConfig{EnableCDI: true, CDISpecDirs: []string{"/etc/cdi"}}
	bad.OurSpecs, bad.KubeletVerbosity = []string{"/etc/cdi/dra.voip-claim-1.json"}, "2"
	bad.Errs = map[string]string{"nft": "counter media-ep-1: nftcount: not found"}
	off := goodHost
	off.Errs = map[string]string{"containerd-cdi": "containerd config dump: exit status 1", "systemd-cgroup": "containerd config dump: exit status 1"}
	off.Containerd.EnableCDI, off.Containerd.SystemdCgroup = false, false
	kc := fake.NewClientset(node("a", nil), node("b", nil), node("c", controlPlane), apiserver("kube-apiserver-c"))
	r, err := Preflight(t.Context(), kc, fakeRecords{}, fakeNodes(t, nil, map[string]any{"a": goodHost, "b": bad, "c": off}), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ok   containerd-cdi a", "ok   systemd-cgroup a", "ok   cdi-other-dirs a", "ok   kubelet-verbosity a", "warn nft a: no block checked: no record has one for the node, and no inventory names the node",
		`FAIL containerd-cdi b: cdi_spec_dirs ["/etc/cdi"] has no /var/run/cdi`,
		"FAIL systemd-cgroup b: SystemdCgroup of containerd's runtime runc is not true",
		"FAIL cdi-other-dirs b: specs of kind dra.voip/endpoint outside /var/run/cdi: /etc/cdi/dra.voip-claim-1.json",
		`FAIL kubelet-verbosity b: kubelet logging.verbosity is "2", not 4`,
		"FAIL nft b: counter media-ep-1: nftcount: not found",
		"FAIL containerd-cdi c: containerd config dump: exit status 1",
		"FAIL systemd-cgroup c: containerd config dump: exit status 1",
		"ok   cdi-other-dirs c", "warn nft c: no block checked: no record has one for the node, and no inventory names the node",
	}
	if got := only(lines(t, r), "containerd-cdi", "systemd-cgroup", "cdi-other-dirs", "kubelet-verbosity", "nft"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Only a control-plane node runs a kube-apiserver, whose default Pod Security
// level must be baseline or restricted.
func TestPreflightPodSecurity(t *testing.T) {
	open, unread, worker := goodHost, goodHost, goodHost
	open.PodSecurity, worker.PodSecurity = "privileged", ""
	unread.Errs = map[string]string{"pod-security": "no kube-apiserver process on this node"}
	worker.Errs = unread.Errs
	kc := fake.NewClientset(node("a", controlPlane), node("b", controlPlane), node("c", controlPlane), node("d", nil), apiserver("kube-apiserver-a"))
	facts := map[string]any{"a": goodHost, "b": open, "c": unread, "d": worker}
	r, err := Preflight(t.Context(), kc, fakeRecords{}, fakeNodes(t, nil, facts), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ok   pod-security a",
		`FAIL pod-security b: kube-apiserver enforces the Pod Security level "privileged" by default, not baseline`,
		"FAIL pod-security c: no kube-apiserver process on this node"}
	if got := only(lines(t, r), "pod-security"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	r, err = Preflight(t.Context(), fake.NewClientset(node("d", nil), apiserver("kube-apiserver-d")), fakeRecords{}, fakeNodes(t, nil, facts), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"FAIL pod-security cluster: not checked: no Node has the label node-role.kubernetes.io/control-plane"}
	if got := only(lines(t, r), "pod-security"); !slices.Equal(got, want) {
		t.Errorf("without a control-plane node: %q, want %q", got, want)
	}
}
