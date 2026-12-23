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
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestPreRunGatesPass(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	d := testDeps(t, f)
	rc := runSetup(t, d)
	rc.Sets.Probe = append(rc.Sets.Probe, "worker-b")
	g, err := PreRun(context.Background(), d, rc)
	if err != nil || len(g.NotStarted) > 0 {
		t.Fatalf("a healthy lab: %q, %v", g.NotStarted, err)
	}
	for _, gate := range lab.GateNames[5:20] {
		if !slices.Contains(g.Ran, gate) {
			t.Errorf("gate %s did not run", gate)
		}
	}
	if len(g.VMs) != 5 || g.VMs["ua-2"].Kernel.BootID != "vm-boot" || !g.VMs["ua-1"].Convergence.Converged {
		t.Errorf("VM facts %+v", g.VMs)
	}
	if _, ok := g.ConvergenceSeconds["worker-b"]; !ok || len(g.ConvergenceSeconds) != 3 {
		t.Errorf("convergence seconds %v", g.ConvergenceSeconds)
	}
	for _, name := range []string{"host.json", "vms.json", "kernel.json", "nft-ruleset.txt", "meminfo.txt", "routes.json", "runs-since-revert.json"} {
		if _, err := os.Stat(filepath.Join(rc.Dir, "lab/before", name)); err != nil {
			t.Error(err)
		}
	}
}

func TestPreRunConvergenceTimesOut(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		return strings.Replace(testTracking, "0.0000001,", "0.5,", 1), nil, where == "ua-2" && argv[0] == "chronyc"
	}
	d := testDeps(t, f)
	start := d.Mono()
	g, err := PreRun(context.Background(), d, runSetup(t, d))
	if err != nil || len(g.NotStarted) != 1 || !strings.HasPrefix(g.NotStarted[0], "declared-limit/chrony-convergence: ua-2: not converged in 15m0s") {
		t.Fatalf("reasons %q, %v", g.NotStarted, err)
	}
	if d.Mono()-start < 15*time.Minute || g.ConvergenceSeconds["ua-2"] < 900 {
		t.Errorf("gave up after %v, ua-2 waited %v s", d.Mono()-start, g.ConvergenceSeconds["ua-2"])
	}
}

func TestPreRunMemoryRecorded(t *testing.T) {
	files := hostFiles()
	files["proc/meminfo"] = &fstest.MapFile{Data: []byte("MemAvailable: 1 kB\n")}
	useHost(t, files)
	d := testDeps(t, newLabFake(t))
	rc := runSetup(t, d)
	if g, err := PreRun(context.Background(), d, rc); err != nil || len(g.NotStarted) != 1 {
		t.Fatalf("%q, %v", g.NotStarted, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/before/meminfo.txt")); err != nil || string(b) != "MemAvailable: 1 kB\n" {
		t.Errorf("meminfo.txt %q, %v", b, err)
	}
}

func TestPreRunNoWaitAfterAFailedGate(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.answer = answerTo("nft list tables", "table ip libvirt_network\n")
	d := testDeps(t, f)
	g, err := PreRun(context.Background(), d, runSetup(t, d))
	if err != nil || len(g.NotStarted) != 1 {
		t.Fatalf("reasons %q, %v", g.NotStarted, err)
	}
	if c := f.called("chronyc"); len(c) > 0 || slices.Contains(g.Ran, lab.ConvergenceGate) {
		t.Errorf("waited for chrony after a gate failed: %q", c)
	}
}

func TestPreRunKeepsReasonsOnError(t *testing.T) {
	files := hostFiles()
	files["proc/sys/kernel/tainted"] = &fstest.MapFile{Data: []byte("512\n")}
	useHost(t, files)
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return "", errors.New("ip rule failed"), strings.Join(argv, " ") == "ip rule"
	}
	d := testDeps(t, f)
	g, err := PreRun(context.Background(), d, runSetup(t, d))
	if err == nil || len(g.NotStarted) != 1 || !strings.HasPrefix(g.NotStarted[0], "precondition/kernel-taint: lab-host: tainted is 512") {
		t.Fatalf("%q, %v", g.NotStarted, err)
	}
	if o := Outcomes(g.Ran, g.NotStarted); o[slices.Index(lab.GateNames, "kernel-taint")].OK {
		t.Error("kernel-taint ok on a tainted host")
	}
}
