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

package g0a

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestEvidenceNoHostPaths(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" || home == "/" {
		t.Skip("no home directory")
	}
	parent, err := os.MkdirTemp(home, "dravoip-mask-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	dir := filepath.Join(parent, "run")
	runID := "20251203T235959Z-abcd"
	// What podman and the containers say names the run directory and the
	// home directory, as podman's storage errors do.
	f := m01Host(t).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}}`, fixed(runID+"\n", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed(runID+"\n", nil)).
		on("ps -a --filter label=io.dravoip.run="+runID, fixed("", nil)).
		on("network ls --filter label=io.dravoip.run="+runID, fixed("", nil)).
		on("logs dravoip-g0a-relay-1", fixed("Startup complete\nreading "+dir+"/kamailio and "+home+"/.local/share/containers\n", nil)).
		on("exec dravoip-g0a-ua-a sh -c printf", fixed("", &containers.ExitError{Code: 1, Stderr: "open " + dir + "/ua-a/out: denied by " + home + "/x"})).
		on("version --format", fixed("5.4.2\n", nil))
	// A clock at the capture's time, so that the record of the run is valid.
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	d := m01Deps(t, f)
	d.now, d.sleep = clk.now, clk.sleep
	d.waitCallEnd = func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
		return clk.now(), nil
	}
	// As DefaultTcpdump runs it.
	cmd := d.td.Command
	d.td.Command = func(bridge string) *exec.Cmd {
		c := cmd(bridge)
		c.Args = append(c.Args, "--immediate-mode")
		return c
	}
	s, runErr := runSession(t.Context(), d, topology.G0a(), dir, runID, m01)
	if runErr == nil || !strings.Contains(runErr.Error(), dir) {
		t.Fatalf("run error %v, want one naming %s", runErr, dir)
	}
	checks := MaskPaths(dir, append([]Check{RunCheck(runErr, s)}, Analyze(dir, topology.G0a(), m01)...))
	var b bytes.Buffer
	if err := WriteReport(&b, checks); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "smoke.txt", b.String())
	if !strings.Contains(b.String(), "open ./ua-a/out: denied by ~/x") {
		t.Errorf("smoke.txt does not show the paths relative:\n%s", b.String())
	}
	r, err := Evidence(EvidenceInput{Dir: dir, CaseID: "M01", Topology: topology.G0a(), Call: m01, Session: s, Runtime: f.runtime()})
	if err != nil {
		t.Fatal(err)
	}
	r.Smoke = SmokeChecks(checks)
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	// The host's name, $HOME and /home/ are among what the check looks for.
	mask := exec.Command("../../../hack/verify-evidence-mask.sh", dir)
	mask.Env = append(os.Environ(), "MASK_PATTERNS="+parent)
	out, err := mask.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 2 {
		t.Skipf("verify-evidence-mask.sh: %s", out)
	}
	if err != nil {
		t.Errorf("verify-evidence-mask.sh: %v\n%s", err, out)
	}
}
