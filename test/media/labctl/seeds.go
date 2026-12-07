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
	"fmt"
	"os"
	"path/filepath"
	"strings"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// keygen makes a new ed25519 key pair at p and returns the public line.
// Each build has its own directory, so p never exists before.
func (u *upRun) keygen(ctx context.Context, p, comment string) (string, error) {
	argv := []string{"ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", p}
	if _, _, err := u.e.Exec(ctx, argv, nil); err != nil {
		return "", fmt.Errorf("ssh-keygen %s: %w", p, err)
	}
	pub, err := os.ReadFile(p + ".pub")
	return strings.TrimSpace(string(pub)), err
}

// seeds makes the build's ssh keys and each VM's host key and cloud-init
// seed, installed 0600 as root. Keys, known_hosts and seed files stay in
// the build's ssh/ and seed/ directories, 0700, until down removes them.
func seeds(ctx context.Context, u *upRun) error {
	sshDir := filepath.Join(u.a.dir(), "ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		return err
	}
	user := cmp.Or(u.o.VMUser, "dravoip")
	key := filepath.Join(sshDir, "id_ed25519")
	auth, err := u.keygen(ctx, key, "dravoip-lab-"+u.rec.BuildID)
	if err != nil {
		return err
	}
	files, err := labfiles.Load()
	if err != nil {
		return err
	}
	var known strings.Builder
	for _, vm := range u.e.Lab.VMs {
		hostKey := filepath.Join(sshDir, "host-"+vm.Name)
		pub, err := u.keygen(ctx, hostKey, "dravoip-lab-"+vm.Name)
		if err != nil {
			return err
		}
		priv, err := os.ReadFile(hostKey)
		if err != nil {
			return err
		}
		f := strings.Fields(pub)
		fmt.Fprintf(&known, "%s %s %s\n", vm.Mgmt, f[0], f[1])
		in := lab.SeedInput{VM: vm, BuildID: u.rec.BuildID, User: user, AuthorizedKey: auth,
			HostKeyPrivate: string(priv), HostKeyPublic: pub, Versions: lab.DefaultVersions()}
		if err := u.seed(ctx, in, files); err != nil {
			return fmt.Errorf("seed of %s: %w", vm.Name, err)
		}
	}
	kh := filepath.Join(sshDir, "known_hosts")
	if err := os.WriteFile(kh, []byte(known.String()), 0o600); err != nil {
		return err
	}
	u.e.SSH = lab.SSH{User: user, Key: key, KnownHosts: kh}
	return nil
}

// seed writes one VM's cloud-init files, makes seed.iso with
// cloud-localds and installs it 0600 as root.
func (u *upRun) seed(ctx context.Context, in lab.SeedInput, files labfiles.VMFiles) error {
	dir := filepath.Join(u.a.dir(), "seed", in.VM.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	md, err := lab.MetaData(in)
	if err != nil {
		return err
	}
	nc, err := u.e.Lab.NetworkConfig(in.VM)
	if err != nil {
		return err
	}
	ud, err := lab.UserData(in, files)
	if err != nil {
		return err
	}
	for name, b := range map[string][]byte{"meta-data": md, "network-config": nc, "user-data": ud} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return err
		}
	}
	iso := filepath.Join(dir, "seed.iso")
	argv := []string{"cloud-localds", "-N", filepath.Join(dir, "network-config"), iso, filepath.Join(dir, "user-data"), filepath.Join(dir, "meta-data")}
	if _, _, err := u.e.Exec(ctx, argv, nil); err != nil {
		return fmt.Errorf("cloud-localds: %w", err)
	}
	// cloud-localds makes it 0644 but for the umask; it holds a host key.
	fi, err := os.Lstat(iso)
	if err != nil {
		return fmt.Errorf("cloud-localds left no %s: %w", iso, err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s holds a private host key and is %v: run labctl with umask 077", iso, fi.Mode())
	}
	dst := lab.SeedPath(in.VM.Name)
	if err := u.make(ctx, Resource{Kind: KindFile, Name: dst}, "install", "-m", "0600", "-o", "root", "-g", "root", iso, dst); err != nil {
		return err
	}
	return checkSecret(dst)
}
