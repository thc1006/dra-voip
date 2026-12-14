//go:build g0a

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

package nat_test

import (
	"bytes"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestCallThroughNAT runs the M01 call on rootless podman with ua-a behind
// the NAT in each mode, with the run directories under _output/g0a-nat/,
// and checks that each UA's recording holds its peer's tone. RunNAT
// checks the NAT's mappings. The smoke checks of each run are in its
// smoke.txt, and only the tone checks count here.
func TestCallThroughNAT(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err == nil {
		_, err = os.Stat(filepath.Join(root, "go.mod"))
	}
	if err != nil {
		t.Fatal(err)
	}
	// g0a reads the build records under _output/images.
	t.Chdir(root)
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.UseInstance(os.Getenv("DRAVOIP_PODMAN_ROOT"), os.Getenv("DRAVOIP_PODMAN_RUNROOT")); err != nil {
		t.Fatal(err)
	}
	// A SIGINT a few minutes before go test -timeout cancels the run, which
	// RunNAT still tears down.
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt)
	defer stop()
	if deadline, ok := t.Deadline(); ok {
		timer := time.AfterFunc(time.Until(deadline)-3*time.Minute, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
		defer timer.Stop()
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	for _, m := range []nat.Mode{nat.Preserve, nat.Rewrite} {
		runID := g0a.NewRunID()
		dir := filepath.Join(root, "_output/g0a-nat", runID)
		t.Logf("%s: run directory %s", m, dir)
		_, err := g0a.RunNAT(ctx, rt, g0a.TcpdumpFor(rt), dir, runID, c, m)
		if err != nil {
			t.Errorf("%s: %v", m, err)
			continue
		}
		checks := g0a.Analyze(dir, topology.G0a(), c)
		var b bytes.Buffer
		_ = g0a.WriteReport(&b, checks) // a bytes.Buffer does not fail
		if err := os.WriteFile(filepath.Join(dir, "smoke.txt"), b.Bytes(), 0o644); err != nil {
			t.Error(err)
		}
		tones := 0
		for _, ch := range checks {
			if ch.Name == "ua-a tone" || ch.Name == "ua-b tone" {
				tones++
				if ch.Err != nil {
					t.Errorf("%s: %s: %v", m, ch.Name, ch.Err)
				}
			}
		}
		if tones != 2 {
			t.Errorf("%s: %d tone checks, want 2", m, tones)
		}
	}
}
