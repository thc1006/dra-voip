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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

var throughSeeds = append(slices.Clone(bootAndDisks), upPhase{"seeds", seeds})

func needKeygen(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Fatalf("these tests need ssh-keygen: %v", err)
	}
}

func TestUpSeeds(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	e, _, err := upWith(t, h, UpOptions{BaseImage: baseImage(t), VMUser: "dravoip"}, throughSeeds...)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.StateDir, "builds", testBuild)
	known, err := os.ReadFile(filepath.Join(dir, "ssh", "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(known), "\n"), "\n")
	for i, vm := range lab.G0b().VMs {
		f := strings.Fields(lines[i])
		pub, err := os.ReadFile(filepath.Join(dir, "ssh", "host-"+vm.Name+".pub"))
		if err != nil || len(f) != 3 || f[0] != vm.Mgmt.String() || f[1] != "ssh-ed25519" || !strings.HasPrefix(string(pub), f[1]+" "+f[2]+" dravoip-lab-"+vm.Name) {
			t.Errorf("known_hosts line %q for %s: %v", lines[i], vm.Name, err)
		}
		seed := filepath.Join(dir, "seed", vm.Name)
		ud, err := os.ReadFile(filepath.Join(seed, "user-data"))
		if err != nil || !strings.Contains(string(ud), "OPENSSH PRIVATE KEY") || !strings.Contains(string(ud), `"name": "dravoip"`) {
			t.Errorf("user-data of %s: %v", vm.Name, err)
		}
		want := "cloud-localds -N " + seed + "/network-config " + seed + "/seed.iso " + seed + "/user-data " + seed + "/meta-data"
		if !slices.ContainsFunc(h.calls, func(c []string) bool { return strings.Join(c, " ") == want }) {
			t.Errorf("no %q", want)
		}
		if h.files[lab.SeedPath(vm.Name)].mode != 0o600 {
			t.Errorf("seed of %s is %v", vm.Name, h.files[lab.SeedPath(vm.Name)].mode)
		}
	}
	for _, p := range []string{"ssh", "seed", "seed/cp", "ssh/id_ed25519", "ssh/host-ua-1", "seed/ua-1/user-data", "seed/ua-1/seed.iso", "ssh/known_hosts"} {
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
}

func TestUpSeedsTwice(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = newTools(h).exec
	forUp(t, upPhase{"seeds", seeds})
	keys := map[string]bool{}
	for _, id := range []string{testBuild, otherBuild} {
		newBuildID = func(time.Time) (string, error) { return id, nil }
		if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
			t.Fatal(err)
		}
		k, err := os.ReadFile(filepath.Join(e.StateDir, "builds", id, "ssh", "id_ed25519"))
		if err != nil {
			t.Fatal(err)
		}
		keys[string(k)] = true
		// Clear the way for the next build as down would.
		for _, p := range []string{"current", "pending"} {
			_ = os.Remove(filepath.Join(e.StateDir, p))
		}
		h.files = map[string]fakeFile{}
	}
	if len(keys) != 2 {
		t.Error("two builds share a key")
	}
}

func TestUpNoWorldReadableSecrets(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	if _, _, err := upWith(t, h, UpOptions{BaseImage: baseImage(t), VMUser: "dravoip"}, throughSeeds...); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range h.calls {
		k := strings.Join(c, " ")
		if strings.Contains(k, "chmod") {
			t.Errorf("chmod: %q", k)
		}
		if c[0] == "sudo" && c[3] == "install" && (strings.HasSuffix(k, ".qcow2") || strings.HasSuffix(k, "-seed.iso")) {
			n++
			if c[5] != "0600" {
				t.Errorf("%q", k)
			}
		}
	}
	if n != 10 {
		t.Errorf("%d installs of disks and seeds", n)
	}
}

func TestUpSeedReadableByOthers(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		out, stderr, err := tl.exec(ctx, argv, stdin)
		if argv[0] == "cloud-localds" {
			_ = os.Chmod(argv[3], 0o644)
		}
		return out, stderr, err
	}
	forUp(t, upPhase{"seeds", seeds})
	_, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "umask 077") {
		t.Errorf("up: %v", err)
	}
	if slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "sudo" && c[3] == "install" }) {
		t.Error("installed a seed others can read")
	}
}

func TestUpSeedMissing(t *testing.T) {
	needKeygen(t)
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	tl.skip = "seed.iso"
	e.Exec = tl.exec
	forUp(t, upPhase{"seeds", seeds})
	_, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "cloud-localds left no") {
		t.Errorf("up: %v", err)
	}
	if s := load(t, e.StateDir); buildOf(s.Pending) != testBuild+"/failed" || s.Pending.StateFile.Phase != "seeds" {
		t.Errorf("pending %s", buildOf(s.Pending))
	}
	if slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "sudo" && c[3] == "install" }) {
		t.Error("installed a seed that is not there")
	}
}
