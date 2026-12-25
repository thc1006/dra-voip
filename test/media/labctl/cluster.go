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
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// versions are the pinned versions and tokenRand the source of bootstrap
// tokens; tests replace them.
var (
	versions            = lab.DefaultVersions
	tokenRand io.Reader = rand.Reader
)

const (
	// kubeadmDir is where the kubeadm configs go on a node, and is
	// removed with them.
	kubeadmDir = "/var/lib/dravoip/kubeadm/config"
	// flannelDir is where the patched flannel manifest goes on cp.
	flannelDir = "/var/lib/dravoip/kubeadm/flannel"
	adminConf  = "/etc/kubernetes/admin.conf"
	// kubeadmTimeout bounds kubeadm init and join in the VM, in seconds,
	// as in the 2026-12-07 bring-up, where each took under a minute.
	kubeadmTimeout = "900"
	criWait        = 120 * time.Second
	criRetry       = 2 * time.Second
)

// cluster is a kubeadm bootstrap of the lab: e reaches the VMs, dir is
// the build's directory and token the bootstrap token, kept out of every
// message.
type cluster struct {
	e     Env
	dir   string
	token string
	cp    lab.VM
}

// Cluster bootstraps Kubernetes on the VMs of the pending lab build:
// kubeadm init on cp, join on the workers, flannel and CoreDNS.
func Cluster(ctx context.Context, e Env) error {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return err
	}
	if s.Pending == nil {
		return errors.New("no pending lab build to bootstrap")
	}
	return clusterIn(ctx, e, s.Pending.dir())
}

func clusterPhase(ctx context.Context, u *upRun) error { return clusterIn(ctx, u.e, u.a.dir()) }

func clusterIn(ctx context.Context, e Env, dir string) error {
	c := &cluster{e: e, dir: dir}
	for _, vm := range e.Lab.VMs {
		if vm.Role == lab.RoleControlPlane {
			c.cp = vm
		}
	}
	if c.cp.Name == "" {
		return errors.New("the lab has no control plane VM")
	}
	var err error
	if c.token, err = lab.NewBootstrapToken(tokenRand); err != nil {
		return err
	}
	if err := c.bootstrap(ctx); err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), c.token, "<token>"))
	}
	return nil
}

func (c *cluster) bootstrap(ctx context.Context) error {
	init, err := lab.KubeadmInit(c.e.Lab, versions(), c.token)
	if err != nil {
		return err
	}
	if err := c.push(ctx, c.cp, "init.json", init); err != nil {
		return err
	}
	if _, err := c.on(ctx, c.cp, "sudo", "timeout", kubeadmTimeout, "kubeadm", "init", "--config", kubeadmDir+"/init.json"); err != nil {
		return err
	}
	ca, err := c.on(ctx, c.cp, "sudo", "cat", "--", "/etc/kubernetes/pki/ca.crt")
	if err != nil {
		return err
	}
	hash, err := lab.CACertHash(ca)
	if err != nil {
		return err
	}
	for _, vm := range c.e.Lab.VMs {
		if vm.Role != lab.RoleWorker {
			continue
		}
		join, err := lab.KubeadmJoin(c.e.Lab, vm, c.token, hash)
		if err != nil {
			return err
		}
		if err := c.push(ctx, vm, "join.json", join); err != nil {
			return err
		}
		if _, err := c.on(ctx, vm, "sudo", "timeout", kubeadmTimeout, "kubeadm", "join", "--config", kubeadmDir+"/join.json"); err != nil {
			return err
		}
	}
	if err := c.flannel(ctx); err != nil {
		return err
	}
	return c.finish(ctx)
}

// finish pins CoreDNS to cp, adds the G0b namespace, waits for the nodes
// and CoreDNS, keeps the admin kubeconfig in the build, and removes the
// bootstrap token, every copy of the kubeadm configs and the flannel
// manifest, so none is left in a VM or the base snapshot; the token's two
// hour TTL is only a second guard.
func (c *cluster) finish(ctx context.Context) error {
	// One key is added: a JSON patch add of the whole nodeSelector would
	// drop kubeadm's kubernetes.io/os.
	for _, args := range [][]string{
		{"patch", "deployment", "coredns", "-n", "kube-system", "--type=json", "-p",
			`[{"op":"add","path":"/spec/template/spec/nodeSelector/node-role.kubernetes.io~1control-plane","value":""}]`},
		{"create", "namespace", "dravoip-g0b"},
		{"wait", "--for=condition=Ready", "node", "--all", "--timeout=600s"},
		{"rollout", "status", "deployment/coredns", "-n", "kube-system", "--timeout=300s"},
	} {
		if _, err := c.kubectl(ctx, args...); err != nil {
			return err
		}
	}
	conf, err := c.on(ctx, c.cp, "sudo", "cat", "--", adminConf)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.dir, "kubeconfig"), conf, 0o600); err != nil {
		return err
	}
	// The ID names the token; its secret half stays out of the argv.
	id, _, _ := strings.Cut(c.token, ".")
	if _, err := c.on(ctx, c.cp, "sudo", "kubeadm", "token", "delete", id); err != nil {
		return err
	}
	for _, vm := range c.e.Lab.VMs {
		dirs := []string{kubeadmDir}
		if vm.Role == lab.RoleControlPlane {
			dirs = append(dirs, flannelDir)
		}
		if vm.Role != lab.RoleUA {
			if _, err := c.on(ctx, vm, append([]string{"rm", "-r", "--"}, dirs...)...); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(filepath.Join(c.dir, "kubeadm"))
}

// kubectl runs kubectl in cp with the admin kubeconfig: the lab host's
// own kubectl is an old, held version.
func (c *cluster) kubectl(ctx context.Context, args ...string) ([]byte, error) {
	return c.on(ctx, c.cp, append([]string{"sudo", "kubectl", "--kubeconfig", adminConf}, args...)...)
}

// flannel applies the pinned flannel release manifest, its images pinned
// by digest and its interface set to mgmt0, and checks the DaemonSet as
// applied, container by container.
func (c *cluster) flannel(ctx context.Context) error {
	v := versions()
	manifest, err := flannelManifest(ctx, c.e, v)
	if err != nil {
		return err
	}
	patched, err := lab.PatchFlannelPinned(manifest, v)
	if err != nil {
		return err
	}
	local := filepath.Join(c.dir, "kubeadm", "flannel")
	if err := os.MkdirAll(local, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(local, "flannel.yml"), patched, 0o600); err != nil {
		return err
	}
	if _, err := lab.PushFiles(ctx, c.e.Exec, c.e.SSH, c.cp.Mgmt, local, flannelDir); err != nil {
		return err
	}
	if _, err := c.kubectl(ctx, "apply", "-f", flannelDir+"/flannel.yml"); err != nil {
		return err
	}
	ds, err := c.kubectl(ctx, "get", "daemonset", "kube-flannel-ds", "-n", "kube-flannel", "-o", "json")
	if err != nil {
		return err
	}
	return lab.CheckFlannelDaemonSet(ds, v, "mgmt0")
}

// flannelFile is the file name of the release's kube-flannel.yml in the
// cache.
func flannelFile(v lab.Versions) string { return "kube-flannel-" + v.Flannel + ".yml" }

// flannelManifest returns the release's kube-flannel.yml from the cache in
// ~/.cache/dra-voip-lab, downloaded first if it is not there or its SHA-256
// is not the pinned one. Only the pinned bytes are returned or cached.
func flannelManifest(ctx context.Context, e Env, v lab.Versions) ([]byte, error) {
	p, err := cacheFile(flannelFile(v))
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err == nil && hexSHA256(b) == v.FlannelManifestSHA256 {
		return b, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	// Missing, or left empty by a crash: download it again.
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	tmp := p + ".download"
	_, _, err = e.Exec(ctx, curl(tmp, v.FlannelManifestURL), nil)
	if err == nil {
		b, err = os.ReadFile(tmp)
	}
	_ = os.Remove(tmp)
	if err == nil && hexSHA256(b) != v.FlannelManifestSHA256 {
		err = fmt.Errorf("it has SHA-256 %s, not the pinned %s", hexSHA256(b), v.FlannelManifestSHA256)
	}
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", v.FlannelManifestURL, err)
	}
	if err := writeFile(p, b); err != nil {
		return nil, err
	}
	return b, nil
}

func (c *cluster) on(ctx context.Context, vm lab.VM, remote ...string) ([]byte, error) {
	out, err := c.e.onVM(ctx, vm, remote...)
	if err != nil {
		return out, fmt.Errorf("on %s: %s: %w", vm.Name, strings.Join(remote, " "), err)
	}
	return out, nil
}

// push copies one kubeadm config to kubeadmDir on vm, once its CRI
// answers: kubeadm must not start before containerd does.
func (c *cluster) push(ctx context.Context, vm lab.VM, name string, data []byte) error {
	if err := c.waitCRI(ctx, vm); err != nil {
		return err
	}
	local := filepath.Join(c.dir, "kubeadm", vm.Name)
	if err := os.MkdirAll(local, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(local, name), data, 0o600); err != nil {
		return err
	}
	_, err := lab.PushFiles(ctx, c.e.Exec, c.e.SSH, vm.Mgmt, local, kubeadmDir)
	return err
}

// waitCRI waits until crictl info, a call through the CRI socket, says
// RuntimeReady with runc in the systemd cgroup. NetworkReady waits for
// the CNI.
func (c *cluster) waitCRI(ctx context.Context, vm lab.VM) error {
	deadline := c.e.Now().Add(criWait)
	for {
		out, err := c.on(ctx, vm, "sudo", "crictl", "info")
		if err == nil {
			err = criReady(out)
		}
		if err == nil {
			return nil
		}
		if !c.e.Now().Add(criRetry).Before(deadline) {
			return fmt.Errorf("the CRI of %s is not ready in %v: %w", vm.Name, criWait, err)
		}
		if err := c.e.Sleep(ctx, criRetry); err != nil {
			return err
		}
	}
}

// criReady reads crictl info: RuntimeReady true and runc's SystemdCgroup.
func criReady(info []byte) error {
	var v struct {
		Status struct {
			Conditions []criCondition `json:"conditions"`
		} `json:"status"`
		Config struct {
			Containerd struct {
				Runtimes map[string]struct {
					Options struct {
						SystemdCgroup bool `json:"SystemdCgroup"`
					} `json:"options"`
				} `json:"runtimes"`
			} `json:"containerd"`
		} `json:"config"`
	}
	if err := json.Unmarshal(info, &v); err != nil {
		return fmt.Errorf("crictl info: %w", err)
	}
	switch {
	case !slices.Contains(v.Status.Conditions, criCondition{"RuntimeReady", true}):
		return errors.New("RuntimeReady is not true")
	case !v.Config.Containerd.Runtimes["runc"].Options.SystemdCgroup:
		return errors.New("runc does not use the systemd cgroup driver")
	}
	return nil
}
