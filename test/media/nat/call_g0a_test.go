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
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestCallThroughNAT runs the M01 call on rootless podman with ua-a behind
// the NAT in each mode, and in mode rewrite with the return path to ua-a
// dropped, with the run directories under _output/g0a-nat/. Each UA's
// recording must hold its peer's tone, except ua-a's without a return
// path. RunNAT checks the NAT's mappings. AnalyzeNAT's checks of each
// run are in its smoke.txt: its SIP, RTP, NG and NAT checks must pass,
// but for the RTP to ua-a inside the NAT without a return path, which
// must fail, and its tone checks as toneErrs judges them. ctevents, built
// here, records the router's conntrack events, which eventsErr judges.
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
	ctevents := filepath.Join(t.TempDir(), "ctevents")
	build := exec.Command("go", "build", "-o", ctevents, "./test/media/cmd/ctevents")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ctevents: %v\n%s", err, out)
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	for _, tc := range []struct {
		name string
		mode nat.Mode
		drop bool
	}{{"preserve", nat.Preserve, false}, {"rewrite", nat.Rewrite, false}, {"rewrite, return dropped", nat.Rewrite, true}} {
		runID := lab.NewRunID()
		dir := filepath.Join(root, "_output/g0a-nat", runID)
		t.Logf("%s: run directory %s", tc.name, dir)
		_, err := g0a.RunNAT(ctx, rt, g0a.TcpdumpFor(rt), dir, runID, c, tc.mode, tc.drop, ctevents)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		checks := g0a.AnalyzeNAT(dir, topology.G0a(), c, tc.mode)
		var b bytes.Buffer
		_ = g0a.WriteReport(&b, checks) // a bytes.Buffer does not fail
		if err := os.WriteFile(filepath.Join(dir, "smoke.txt"), b.Bytes(), 0o644); err != nil {
			t.Error(err)
		}
		for _, err := range toneErrs(dir, checks, tc.drop) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if err := eventsErr(dir); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		for _, ch := range checks {
			judged := slices.ContainsFunc([]string{"sip ", "rtp ", "ng ", "nat "}, func(p string) bool { return strings.HasPrefix(ch.Name, p) })
			if fail := tc.drop && ch.Name == "nat rtp relay-1 to ua-a"; judged && (ch.Err != nil) != fail {
				t.Errorf("%s: %s: %v, want failed %v", tc.name, ch.Name, ch.Err, fail)
			}
		}
	}
}
