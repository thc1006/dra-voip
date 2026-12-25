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

package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestInstance(t *testing.T) {
	// A podman that logs each call, then answers as in TestConmonScan.
	bin := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "$0.log"
[ "$1" = --root ] && shift 4
case "$*" in
"container exists"* | "network exists"* | "network create"*) exit 1 ;;
"image inspect --format {{.Id}}"*) echo 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef ;;
"image inspect --format {{json"*) echo '{}' ;;
"image inspect"*) echo patched ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	// The host's MemAvailable must not refuse the run first.
	t.Setenv(g0a.MinAvailableVar, "0")
	root, runRoot := t.TempDir(), fmt.Sprintf("/run/user/%d/dravoip-g0a-test", os.Getuid())
	t.Setenv("DRAVOIP_PODMAN_RUNROOT", runRoot)
	code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run"), "-podman-root", root)
	if code != 1 || !strings.Contains(stderr, "create network") {
		t.Errorf("exit %d, stderr %q; want 1 and the failed network create", code, stderr)
	}
	b, err := os.ReadFile(filepath.Join(bin, "podman.log"))
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "network create") }) {
		t.Fatalf("no network create among the calls %q", calls)
	}
	// Only the count of running containers reads the default instance too.
	for _, c := range calls {
		if !strings.HasPrefix(c, "--root "+root+" --runroot "+runRoot+" ") && c != "ps --filter label=io.dravoip.tool=g0run --format {{.Names}}" {
			t.Errorf("podman %s: want the instance's --root and --runroot first", c)
		}
	}
}

func TestInstanceRefused(t *testing.T) {
	called := fakePodman(t, "")
	home, _ := os.UserHomeDir()
	for _, inst := range [][]string{
		{"-podman-root", "/r", "-podman-runroot", filepath.Join(home, ".local/share/dra-voip/run")},
		{"-podman-root", "/r"},
		{"-podman-runroot", fmt.Sprintf("/run/user/%d/x", os.Getuid())},
	} {
		for _, kind := range []string{"m01", "portblock"} {
			args := append([]string{kind, "-out", filepath.Join(t.TempDir(), "run")}, inst...)
			if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run m01") {
				t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
			}
		}
	}
	kind := []string{"m01", "-out", filepath.Join(t.TempDir(), "run"), "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24",
		"-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv}
	runRoot := fmt.Sprintf("/run/user/%d/x", os.Getuid())
	if code, _, stderr := run2(append(kind, "-podman-root", "/r", "-podman-runroot", runRoot)...); code != 2 || !strings.Contains(stderr, "-network runs in the default libpod instance") {
		t.Errorf("-network with an instance: exit %d, stderr %q; want 2 and the default instance", code, stderr)
	}
	t.Setenv("DRAVOIP_PODMAN_ROOT", "/r")
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 2 || !strings.Contains(stderr, "runroot") {
		t.Errorf("DRAVOIP_PODMAN_ROOT alone: exit %d, stderr %q; want 2 and no runroot", code, stderr)
	}
	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
}

// TestInstanceRefusedFirst checks that wrong instance flags are a usage
// error also on a host short of memory and without podman.
func TestInstanceRefusedFirst(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv(g0a.MinAvailableVar, "65535")
	args := []string{"m01", "-out", filepath.Join(t.TempDir(), "run"), "-podman-root", "/r"}
	if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run m01") {
		t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
	}
}

func TestInstanceNotForNetwork(t *testing.T) {
	// The kind network is in the default instance, so the variables a
	// shell exports for G0a do not move a run of -network.
	t.Setenv("DRAVOIP_PODMAN_ROOT", "/r")
	t.Setenv("DRAVOIP_PODMAN_RUNROOT", fmt.Sprintf("/run/user/%d/x", os.Getuid()))
	fakeRun(t, nil, func() {})
	var global []string
	run := runM01
	runM01 = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		global = rt.Global()
		return run(ctx, rt, td, tp, dir, runID, c, v)
	}
	code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run"), "-network", "dravoip-g1-demo", "-subnet", "10.89.1.0/24",
		"-relay", "10.89.1.3", "-relay-ng-port", "25001", "-relay-media", "20000-20255", "-relay-image", relayImage, "-relay-argv", relayArgv)
	if code != 0 || len(global) > 0 {
		t.Errorf("exit %d, stderr %q, instance flags %q; want 0 and none", code, stderr, global)
	}
}
