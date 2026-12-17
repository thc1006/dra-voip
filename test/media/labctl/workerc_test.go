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
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// workerCLab is a current build made through the domains phase.
func workerCLab(t *testing.T) (*fakeHost, Env, UpOptions) {
	t.Helper()
	needKeygen(t)
	h := newFakeHost(t)
	o := UpOptions{BaseImage: baseImage(t), VMUser: "dravoip"}
	e, _, err := upWith(t, h, o, throughDomains...)
	if err != nil {
		t.Fatal(err)
	}
	// As newEnv gives labctl's commands.
	ssh := filepath.Join(e.StateDir, "builds", testBuild, "ssh")
	e.SSH = lab.SSH{User: "dravoip", Key: filepath.Join(ssh, "id_ed25519"), KnownHosts: filepath.Join(ssh, "known_hosts")}
	return h, e, o
}

// worker-c is made as up makes a VM, recorded in the current build, with
// one known_hosts line, and refused while it is there. Once removed it is
// made again under the same records.
func TestCreateWorkerC(t *testing.T) {
	h, e, o := workerCLab(t)
	d := lab.DomainName("worker-c")
	files := []string{lab.DiskPath("worker-c"), lab.SeedPath("worker-c"), lab.SerialPath("worker-c")}
	for round := range 2 {
		if err := CreateWorkerC(t.Context(), e, o); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		u, _ := lab.VMUUID("worker-c")
		if dom := h.domains[d]; dom == nil || dom.state != "running" || dom.uuid != u {
			t.Errorf("round %d: domain %+v, want running with UUID %s", round, dom, u)
		}
		a := load(t, e.StateDir).Current
		if r, ok := recordOf(a, KindDomain, d); !ok || r.Step != StepCreated || r.Detail["uuid"] != u {
			t.Errorf("round %d: domain record %+v", round, r)
		}
		for _, p := range files {
			if r, ok := recordOf(a, KindFile, p); !ok || r.Step != StepCreated {
				t.Errorf("round %d: %s recorded %+v", round, p, r)
			}
		}
		known, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "ssh", "known_hosts"))
		if n := strings.Count(string(known), "\n10.78.0.13 "); err != nil || n != 1 {
			t.Errorf("round %d: %d known_hosts lines of worker-c, %v", round, n, err)
		}
		ev := filepath.Join(e.EvidenceDir, "lab-build", testBuild, "worker-c.json")
		if round == 1 {
			ev += ".again-1"
		}
		var recs []lab.VMRecord
		b, err := os.ReadFile(ev)
		if err == nil {
			err = json.Unmarshal(b, &recs)
		}
		if err != nil || len(recs) != 1 || recs[0].Domain != d || recs[0].MgmtMAC != "52:54:00:4e:00:0d" || recs[0].MediaTap != "lm-worker-c" {
			t.Errorf("round %d: evidence %+v, %v", round, recs, err)
		}
		booted := slices.ContainsFunc(h.calls, func(c []string) bool {
			return c[0] == "ssh" && slices.Contains(c, "dravoip@10.78.0.13") && strings.Contains(c[len(c)-1], "cloud-init")
		})
		if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "first-boot", "worker-c.log")); !booted || err != nil {
			t.Errorf("round %d: first boot waited for %t, its serial log %v", round, booted, err)
		}
		defines := len(h.calls)
		if err := CreateWorkerC(t.Context(), e, o); err == nil || len(h.calls) > defines+1 {
			t.Errorf("round %d: a second create: %v, calls %q", round, err, h.calls[defines:])
		}
		// As labctl worker-c remove will.
		delete(h.domains, d)
		for _, p := range files {
			delete(h.files, p)
		}
		for _, r := range []Resource{{Kind: KindDomain, Name: d}, {Kind: KindFile, Name: files[0]}, {Kind: KindFile, Name: files[1]}, {Kind: KindFile, Name: files[2]}} {
			if err := a.Removed(r); err != nil {
				t.Fatal(err)
			}
		}
	}
}
