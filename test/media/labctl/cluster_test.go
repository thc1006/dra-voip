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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// clusterHost is a build host whose phases are the ssh keys and the
// cluster.
func clusterHost(t *testing.T, vm func(e Env) func(vm, cmd string) ([]byte, error)) (*buildHost, error) {
	l := newBuildHost(t)
	if vm != nil {
		l.tl.vm = vm(l.e)
	}
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	return l, l.up()
}

const kubectl = "sudo kubectl --kubeconfig /etc/kubernetes/admin.conf "

// vmCmds returns the commands up ran on vm, without the pushes.
func vmCmds(l *buildHost, vm string) []string {
	var out []string
	for _, c := range l.h.calls {
		if c[0] == "ssh" && vmOf(c[len(c)-3]) == vm {
			if a := unquote(l.h.t, c[len(c)-1]); a[0] != "sh" {
				out = append(out, strings.Join(a, " "))
			}
		}
	}
	return out
}

func TestClusterWaitsForCRI(t *testing.T) {
	tries := 0
	l, err := clusterHost(t, func(Env) func(vm, cmd string) ([]byte, error) {
		return func(vm, cmd string) ([]byte, error) {
			if vm == "cp" && cmd == "sudo crictl info" {
				switch tries++; tries {
				case 1:
					return nil, &lab.ExitError{Code: 1, Stderr: "connect: connection refused"}
				case 2:
					return []byte(criInfoJSON(false, true)), nil
				}
			}
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := vmCmds(l, "cp"); tries != 3 || got[3] != "sudo timeout 900 kubeadm init --config /var/lib/dravoip/kubeadm/config/init.json" || kubeadmTimeout != "900" ||
		!l.e.Now().Equal(testNow.Add(2*criRetry)) {
		t.Errorf("%d tries, at %v, on cp %q", tries, l.e.Now(), got)
	}
	for name, info := range map[string]string{"never ready": criInfoJSON(false, true), "cgroupfs": criInfoJSON(true, false)} {
		t.Run(name, func(t *testing.T) {
			l, err := clusterHost(t, func(Env) func(vm, cmd string) ([]byte, error) {
				return func(vm, cmd string) ([]byte, error) {
					if vm == "cp" && cmd == "sudo crictl info" {
						return []byte(info), nil
					}
					return nil, nil
				}
			})
			if err == nil || !strings.Contains(err.Error(), "the CRI of cp is not ready in 2m0s") {
				t.Errorf("up: %v", err)
			}
			for _, c := range vmCmds(l, "cp") {
				if strings.Contains(c, "kubeadm") {
					t.Errorf("ran %q", c)
				}
			}
		})
	}
}

// tokenID is the ID of the token in the join config worker-b received.
func tokenID(l *buildHost) string {
	id, _, _ := strings.Cut(strings.Split(strings.Split(joined, `"token": "`)[1], `"`)[0], ".")
	return id
}

// joined is the last join config a fake worker ran kubeadm join with.
var joined string

// keepJoin saves the join config of worker-b before kubeadm join runs.
func keepJoin(l *buildHost) func(vm, cmd string) ([]byte, error) {
	return func(vm, cmd string) ([]byte, error) {
		if vm == "worker-b" && strings.Contains(cmd, "kubeadm join") {
			joined = l.tl.vmFS[vm][kubeadmDir+"/join.json"]
		}
		return nil, nil
	}
}

func TestClusterSequence(t *testing.T) {
	l := newBuildHost(t)
	l.tl.vm = keepJoin(l)
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	err := l.up()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"cp": {"sudo crictl info", "sudo timeout " + kubeadmTimeout + " kubeadm init --config " + kubeadmDir + "/init.json", "sudo cat -- /etc/kubernetes/pki/ca.crt",
			kubectl + "apply -f " + flannelDir + "/flannel.yml", kubectl + "get daemonset kube-flannel-ds -n kube-flannel -o json",
			kubectl + `patch deployment coredns -n kube-system --type=json -p [{"op":"add","path":"/spec/template/spec/nodeSelector/node-role.kubernetes.io~1control-plane","value":""}]`,
			kubectl + "create namespace dravoip-g0b", kubectl + "wait --for=condition=Ready node --all --timeout=600s",
			kubectl + "rollout status deployment/coredns -n kube-system --timeout=300s", "sudo cat -- /etc/kubernetes/admin.conf",
			"sudo kubeadm token delete " + tokenID(l), "rm -r -- " + kubeadmDir + " " + flannelDir},
		"worker-a": {"sudo crictl info", "sudo timeout " + kubeadmTimeout + " kubeadm join --config " + kubeadmDir + "/join.json", "rm -r -- " + kubeadmDir},
		"ua-1":     nil,
	}
	for vm, w := range want {
		if got := vmCmds(l, vm); strings.Join(got, ";") != strings.Join(w, ";") {
			t.Errorf("on %s: %q", vm, got)
		}
	}
	if b, err := os.ReadFile(filepath.Join(l.e.StateDir, "builds", testBuild, "kubeconfig")); err != nil || string(b) != "cp: sudo cat -- /etc/kubernetes/admin.conf\n" {
		t.Errorf("kubeconfig %q %v", b, err)
	}
	for _, c := range l.h.calls {
		if c[0] == "kubectl" || c[0] == "kubeadm" {
			t.Errorf("on the lab host: %q", c)
		}
	}
	var join struct {
		Discovery struct {
			BootstrapToken struct {
				Token        string   `json:"token"`
				CACertHashes []string `json:"caCertHashes"`
			} `json:"bootstrapToken"`
		} `json:"discovery"`
	}
	if err := json.Unmarshal([]byte(joined), &join); err != nil {
		t.Fatal(err)
	}
	hash, _ := lab.CACertHash(testCA)
	if b := join.Discovery.BootstrapToken; len(b.CACertHashes) != 1 || b.CACertHashes[0] != hash || !strings.HasPrefix(b.Token, tokenID(l)+".") {
		t.Errorf("join %+v", b)
	}
}

func TestClusterTokenNotLogged(t *testing.T) {
	var log bytes.Buffer
	var token string
	l := newBuildHost(t)
	l.e.Log = &log
	l.tl.vm = func(vm, cmd string) ([]byte, error) {
		if vm == "worker-b" && strings.Contains(cmd, "kubeadm join") {
			token = strings.Split(strings.Split(l.tl.vmFS["cp"][kubeadmDir+"/init.json"], `"token": "`)[1], `"`)[0]
			return nil, &lab.ExitError{Code: 1, Stderr: "bad token " + token}
		}
		return nil, nil
	}
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	err := l.up()
	if err == nil || token == "" || strings.Contains(err.Error(), token) || strings.Contains(log.String(), token) || !strings.Contains(err.Error(), "<token>") {
		t.Errorf("up: %v; token %q", err, token)
	}
}

func TestClusterFlannel(t *testing.T) {
	var got string
	l := newBuildHost(t)
	l.tl.vm = func(vm, cmd string) ([]byte, error) {
		if strings.HasSuffix(cmd, "apply -f "+flannelDir+"/flannel.yml") {
			got = l.tl.vmFS[vm][flannelDir+"/flannel.yml"]
		}
		return nil, nil
	}
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	if err := l.up(); err != nil {
		t.Fatal(err)
	}
	want, err := lab.PatchFlannelPinned([]byte(testFlannel), versions())
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) || !strings.Contains(got, "- --iface=mgmt0") {
		t.Errorf("applied %q", got)
	}
	home, _ := os.UserHomeDir()
	if b, err := os.ReadFile(filepath.Join(home, ".cache", "dra-voip-lab", "kube-flannel-v0.28.11.yml")); err != nil || string(b) != testFlannel {
		t.Errorf("cache %v", err)
	}
	// The cached copy is used again without a download.
	n := len(l.h.calls)
	for _, p := range []string{"current", "pending"} {
		_ = os.Remove(filepath.Join(l.e.StateDir, p))
	}
	newBuildID = func(time.Time) (string, error) { return otherBuild, nil }
	l.tl.vmFS = map[string]map[string]string{} // new VMs
	if err := l.up(); err != nil {
		t.Fatal(err)
	}
	for _, c := range l.h.calls[n:] {
		if c[0] == "curl" {
			t.Errorf("downloaded again: %q", c)
		}
	}
}

// A crash can leave the cached manifest empty.
func TestFlannelManifestEmptyCache(t *testing.T) {
	l := newBuildHost(t)
	p, err := cacheFile(flannelFile(versions()))
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err == nil {
		err = os.WriteFile(p, nil, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	old := fsync
	var synced []string
	fsync = func(f *os.File) error { synced = append(synced, f.Name()); return nil }
	t.Cleanup(func() { fsync = old })
	if b, err := flannelManifest(t.Context(), l.e, versions()); err != nil || string(b) != testFlannel {
		t.Fatalf("got %q, %v; want the pinned manifest", b, err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != testFlannel {
		t.Errorf("cache holds %q, %v; want the pinned manifest", b, err)
	}
	dir := filepath.Dir(p)
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Errorf("cache directory holds %v, %v; want the manifest alone", left, err)
	}
	if len(synced) != 2 || filepath.Dir(synced[0]) != dir || synced[1] != dir {
		t.Errorf("synced %q, want a file in %s, then the directory", synced, dir)
	}
}

// A cached manifest that cannot be read is an error, not a download.
func TestFlannelManifestUnreadable(t *testing.T) {
	l := newBuildHost(t)
	p, err := cacheFile(flannelFile(versions()))
	if err == nil {
		err = os.MkdirAll(p, 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := flannelManifest(t.Context(), l.e, versions()); err == nil {
		t.Error("a directory in the manifest's place was read")
	}
	for _, c := range l.h.calls {
		if c[0] == "curl" {
			t.Errorf("downloaded: %q", c)
		}
	}
}

// A curl left by a killed labctl writes on to the .download it has open,
// not to the new cached copy.
func TestFlannelManifestLeftoverCurl(t *testing.T) {
	l := newBuildHost(t)
	p, err := cacheFile(flannelFile(versions()))
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	leftover, err := os.Create(p + ".download")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leftover.Close() }()
	if _, err := flannelManifest(t.Context(), l.e, versions()); err != nil {
		t.Fatal(err)
	}
	if _, err := leftover.WriteString("leftover"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != testFlannel {
		t.Errorf("cache holds %q, %v; want the pinned manifest", b, err)
	}
}

// A download that fails leaves the cached copy as it was and nothing else.
func TestFlannelManifestDownloadFails(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		sent             string
		curlErr, syncErr error
		want             string
	}{
		"curl":       {testFlannel[:9], broken, nil, "broken"},
		"fsync":      {testFlannel, nil, broken, "broken"},
		"other file": {"other", nil, nil, "not the pinned"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBuildHost(t)
			p, err := cacheFile(flannelFile(versions()))
			if err == nil {
				err = os.MkdirAll(filepath.Dir(p), 0o700)
			}
			if err == nil {
				err = os.WriteFile(p, []byte("old"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			old := fsync
			fsync = func(*os.File) error { return tc.syncErr }
			t.Cleanup(func() { fsync = old })
			l.e.Exec = func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
				if err := os.WriteFile(argv[slices.Index(argv, "-o")+1], []byte(tc.sent), 0o600); err != nil {
					t.Error(err)
				}
				return nil, nil, tc.curlErr
			}
			if _, err := flannelManifest(t.Context(), l.e, versions()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got error %v, want %q", err, tc.want)
			}
			if b, err := os.ReadFile(p); err != nil || string(b) != "old" {
				t.Errorf("cache holds %q, %v; want the old copy", b, err)
			}
			if left, err := os.ReadDir(filepath.Dir(p)); err != nil || len(left) != 1 {
				t.Errorf("cache directory holds %v, %v; want the old copy alone", left, err)
			}
		})
	}
}

func TestClusterFlannelRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		vm     func(vm, cmd string) ([]byte, error)
		pin    string
		reason string
	}{
		"image by tag": {func(vm, cmd string) ([]byte, error) {
			if strings.HasSuffix(cmd, "get daemonset kube-flannel-ds -n kube-flannel -o json") {
				return []byte(flannelDS("ghcr.io/flannel-io/flannel:v0.28.11", versions().FlannelCNIImage)), nil
			}
			return nil, nil
		}, "", "flannel container"},
		"other manifest": {nil, strings.Repeat("0", 64), "not the pinned"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBuildHost(t)
			if tc.pin != "" {
				pinned := versions
				versions = func() lab.Versions { v := pinned(); v.FlannelManifestSHA256 = tc.pin; return v }
			}
			l.tl.vm = tc.vm
			forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
			if err := l.up(); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("up: %v", err)
			}
			if tc.pin != "" {
				home, _ := os.UserHomeDir()
				if left, _ := os.ReadDir(filepath.Join(home, ".cache", "dra-voip-lab")); len(left) != 0 {
					t.Errorf("cache holds %v", left)
				}
				if slices.Contains(vmCmds(l, "cp"), kubectl+"apply -f "+flannelDir+"/flannel.yml") {
					t.Error("applied an unpinned manifest")
				}
			}
		})
	}
}

func TestClusterTokenRemoved(t *testing.T) {
	l := newBuildHost(t)
	l.tl.vm = keepJoin(l)
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	if err := l.up(); err != nil {
		t.Fatal(err)
	}
	for vm, fsys := range l.tl.vmFS {
		for p := range fsys {
			if strings.HasPrefix(p, "/var/lib/dravoip/kubeadm/") {
				t.Errorf("%s keeps %s", vm, p)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(l.e.StateDir, "builds", testBuild, "kubeadm")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the host keeps the kubeadm configs: %v", err)
	}
	token := strings.Split(strings.Split(joined, `"token": "`)[1], `"`)[0]
	for _, c := range l.h.calls {
		if strings.Contains(strings.Join(c, " "), token) {
			t.Errorf("argv with the token: %q", c)
		}
	}
}

func TestCRIReady(t *testing.T) {
	for name, tc := range map[string]struct {
		info string
		ok   bool
	}{
		"runtime ready":          {criInfoJSON(true, true), true},
		"only the network ready": {`{"status": {"conditions": [{"type": "RuntimeReady", "status": false}, {"type": "NetworkReady", "status": true}]}, "config": {"containerd": {"runtimes": {"runc": {"options": {"SystemdCgroup": true}}}}}}`, false},
		"no runc":                {`{"status": {"conditions": [{"type": "RuntimeReady", "status": true}]}, "config": {"containerd": {"runtimes": {"crun": {"options": {"SystemdCgroup": true}}}}}}`, false},
		"not json":               {"connect: connection refused", false},
	} {
		if err := criReady([]byte(tc.info)); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
