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
// and its record, with MACs, taps and UUID, goes to worker-c.json in the
// build's evidence. It refuses a worker-c domain that is there.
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
	b, err := json.MarshalIndent(u.rec.VMs, "", "  ")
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
	if err := writeFile(kh, []byte(known.String())); err != nil {
		return err
	}
	files, err := labfiles.Load()
	if err != nil {
		return err
	}
	in := lab.SeedInput{VM: v, BuildID: u.rec.BuildID, User: cmp.Or(u.o.VMUser, "dravoip"), AuthorizedKey: strings.TrimSpace(string(auth)),
		HostKeyPrivate: string(priv), HostKeyPublic: pub, Versions: lab.DefaultVersions()}
	return u.seed(ctx, in, files)
}
