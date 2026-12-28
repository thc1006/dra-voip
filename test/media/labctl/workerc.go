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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// workerCSteps make worker-c as up makes a VM, on a lab of worker-c alone.
var workerCSteps = []upPhase{{"disks", disks}, {"seed", seedWorkerC}, {"domains", domains}, {"first-boot", firstBoot}}

// CreateWorkerC makes worker-c for the current build from the base image,
// with its own disk, seed, host key, MACs and UUID, and waits for its
// first boot. Its domain and files are recorded in the build's inventory,
// and its record, which has the facts Checks reads of each VM, goes to
// worker-c.json in the build's evidence. It refuses a worker-c domain that
// is there.
func CreateWorkerC(ctx context.Context, e Env, o UpOptions) error {
	s, err := LoadState(e.StateDir)
	switch {
	case err != nil:
		return err
	case s.Current == nil:
		return errors.New("no current lab build")
	}
	v := lab.WorkerC()
	names, err := e.virshList(ctx, "list", "--all", "--name")
	if err != nil {
		return err
	}
	if slices.Contains(names, lab.DomainName(v.Name)) {
		return fmt.Errorf("%s is there already; remove it first", lab.DomainName(v.Name))
	}
	u := &upRun{e: e, o: o, a: s.Current}
	if err := readJSON(filepath.Join(u.a.dir(), "build.json"), &u.rec); err != nil {
		return err
	}
	// The record keeps what the steps make of worker-c alone.
	u.e.Lab.VMs, u.rec.VMs = []lab.VM{v}, nil
	if u.base, err = u.baseImage(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(u.work(), 0o700); err != nil {
		return err
	}
	for _, p := range workerCSteps {
		if err := p.run(ctx, u); err != nil {
			return fmt.Errorf("worker-c %s: %w", p.name, err)
		}
	}
	r, err := VMFacts(ctx, u.e, v)
	if err != nil {
		return err
	}
	r.Secrets = u.rec.VMs[0].Secrets
	b, err := json.MarshalIndent([]lab.VMRecord{r}, "", "  ")
	dir := filepath.Join(e.EvidenceDir, "lab-build", u.rec.BuildID)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = keepNew(filepath.Join(dir, "worker-c.json"), append(b, '\n'))
	}
	return err
}

// seedWorkerC makes worker-c's host key, pins it in the build's
// known_hosts in place of an earlier one, and makes its seed with the
// build's login key.
func seedWorkerC(ctx context.Context, u *upRun) error {
	v := u.e.Lab.VMs[0]
	dir := filepath.Join(u.a.dir(), "ssh")
	auth, err := os.ReadFile(filepath.Join(dir, "id_ed25519.pub"))
	if err != nil {
		return err
	}
	hostKey := filepath.Join(dir, "host-"+v.Name)
	for _, p := range []string{hostKey, hostKey + ".pub"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	pub, err := u.keygen(ctx, hostKey, "dravoip-lab-"+v.Name)
	if err != nil {
		return err
	}
	priv, err := os.ReadFile(hostKey)
	if err != nil {
		return err
	}
	kh := filepath.Join(dir, "known_hosts")
	old, err := os.ReadFile(kh)
	if err != nil {
		return err
	}
	var known strings.Builder
	for l := range strings.Lines(string(old)) {
		if !strings.HasPrefix(l, v.Mgmt.String()+" ") {
			known.WriteString(l)
		}
	}
	f := strings.Fields(pub)
	fmt.Fprintf(&known, "%s %s %s\n", v.Mgmt, f[0], f[1])
	if err := WriteFile(kh, []byte(known.String())); err != nil {
		return err
	}
	files, err := labfiles.Load()
	if err != nil {
		return err
	}
	in := lab.SeedInput{VM: v, BuildID: u.rec.BuildID, User: cmp.Or(u.o.VMUser, "dravoip"), AuthorizedKey: strings.TrimSpace(string(auth)),
		HostKeyPrivate: string(priv), HostKeyPublic: pub, Versions: u.rec.Versions}
	return u.seed(ctx, in, files)
}

// RemoveWorkerC removes worker-c of build buildID if it is there: it
// saves its serial logs, destroys and undefines its domain by the UUID
// the build recorded, or else worker-c's own as libvirt reads it, removes
// its files, rotated logs too, and reads back that none is left; then
// every record of them is removed. A Node it joined as stays for the run.
func RemoveWorkerC(ctx context.Context, e Env, buildID string) error {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return err
	}
	a := s.Current
	if a == nil || a.StateFile.BuildID != buildID {
		a = s.Pending
	}
	if a == nil || a.StateFile.BuildID != buildID {
		return fmt.Errorf("lab build %s is neither current nor pending", buildID)
	}
	w := e
	w.Lab.VMs = []lab.VM{lab.WorkerC()}
	vm, d := w.Lab.VMs[0].Name, lab.DomainName(w.Lab.VMs[0].Name)
	names, err := e.virshList(ctx, "list", "--all", "--name")
	if err != nil {
		return err
	}
	r, recorded := recordOf(a, KindDomain, d)
	if slices.Contains(names, d) {
		if !recorded {
			return fmt.Errorf("%s is there, but lab build %s does not record it", d, a.StateFile.BuildID)
		}
		// A start that failed after the define left no UUID recorded.
		uuid := r.Detail["uuid"]
		if uuid == "" {
			out, err := e.virsh(ctx, "domuuid", d)
			if want, _ := lab.VMUUID(vm); err == nil && strings.TrimSpace(string(out)) != want {
				err = fmt.Errorf("%s has UUID %q, not worker-c's %s", d, strings.TrimSpace(string(out)), want)
			}
			if err != nil {
				return err
			}
			uuid, _ = lab.VMUUID(vm)
		}
		if err := stopDomain(ctx, w, a.StateFile.BuildID, vm, "destroy", "worker-c-remove"); err != nil {
			return err
		}
		if _, err := e.virsh(ctx, "undefine", "--snapshots-metadata", uuid); err != nil {
			return err
		}
	}
	if names, err = e.virshList(ctx, "list", "--all", "--name"); err == nil && slices.Contains(names, d) {
		err = fmt.Errorf("%s is still there after its undefine", d)
	}
	if err == nil && recorded {
		err = a.Removed(r)
	}
	if err != nil {
		return err
	}
	files, err := workerCFiles(ctx, w)
	for _, p := range files {
		if err == nil {
			_, err = e.sudo(ctx, "rm", "-f", "--", p)
		}
	}
	if err == nil {
		files, err = workerCFiles(ctx, w)
	}
	if err == nil && len(files) > 0 {
		err = fmt.Errorf("%q still there after their removal", files)
	}
	// Also a file whose install failed and that never was there.
	for _, p := range []string{lab.DiskPath(vm), lab.SeedPath(vm), lab.SerialPath(vm)} {
		if f, ok := recordOf(a, KindFile, p); err == nil && ok {
			err = a.Removed(f)
		}
	}
	return err
}

// workerCFiles lists the files of worker-c in the image directory; w's
// lab is worker-c alone.
func workerCFiles(ctx context.Context, w Env) ([]string, error) {
	out, err := w.sudo(ctx, "ls", "-1A", "--", lab.ImageDir)
	var files []string
	for l := range strings.Lines(string(out)) {
		p := lab.ImageDir + "/" + strings.TrimSuffix(l, "\n")
		if class, _ := imageFile(w.Lab, p); class != "" {
			files = append(files, p)
		}
	}
	return files, err
}

// JoinWorkerC joins worker-c of the current build to the lab cluster
// under node name node, which may be an old worker's: kubeadm join with a
// bootstrap token that cp makes for it, deleted after with every copy of
// the config, then a wait for the Node to be Ready.
func JoinWorkerC(ctx context.Context, e Env, node string) error {
	s, err := LoadState(e.StateDir)
	switch {
	case err != nil:
		return err
	case s.Current == nil:
		return errors.New("no current lab build")
	}
	cp, err := e.Lab.VM("cp")
	if err != nil {
		return err
	}
	c := &cluster{e: e, dir: s.Current.dir(), cp: cp}
	err = c.joinAs(ctx, lab.WorkerC(), node)
	if err != nil && c.token != "" {
		err = errors.New(strings.ReplaceAll(err.Error(), c.token, "<token>"))
	}
	return err
}

// joinAs joins vm as node with a token made on cp, which kubeadm prints,
// so that its secret is in no argv.
func (c *cluster) joinAs(ctx context.Context, vm lab.VM, node string) error {
	out, err := c.on(ctx, c.cp, "sudo", "kubeadm", "token", "create", "--ttl", "1h")
	if err != nil {
		return err
	}
	c.token = strings.TrimSpace(string(out))
	id, _, ok := strings.Cut(c.token, ".")
	if !ok {
		return errors.New("kubeadm token create printed no token")
	}
	ca, err := c.on(ctx, c.cp, "sudo", "cat", "--", "/etc/kubernetes/pki/ca.crt")
	var hash string
	if err == nil {
		hash, err = lab.CACertHash(ca)
	}
	as := vm
	as.Name = node
	var join []byte
	if err == nil {
		join, err = lab.KubeadmJoin(c.e.Lab, as, c.token, hash)
	}
	if err == nil {
		err = c.push(ctx, vm, "join.json", join)
	}
	if err == nil {
		_, err = c.on(ctx, vm, "sudo", "timeout", kubeadmTimeout, "kubeadm", "join", "--config", kubeadmDir+"/join.json")
	}
	_, derr := c.on(ctx, c.cp, "sudo", "kubeadm", "token", "delete", id)
	_, rerr := c.on(ctx, vm, "rm", "-r", "--", kubeadmDir)
	if err = errors.Join(err, derr, rerr, os.RemoveAll(filepath.Join(c.dir, "kubeadm"))); err != nil {
		return err
	}
	// kubeadm join can return before kubelet has registered the Node.
	if _, err = c.kubectl(ctx, "wait", "--for=create", "node/"+node, "--timeout=600s"); err != nil {
		return err
	}
	_, err = c.kubectl(ctx, "wait", "--for=condition=Ready", "node/"+node, "--timeout=600s")
	return err
}
