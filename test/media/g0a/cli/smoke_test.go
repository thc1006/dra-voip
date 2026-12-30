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

package cli

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// smokeBudget is left before go test -timeout fires for g0run to tear the
// run down and write its report once it is interrupted: about three
// minutes at worst (TestTeardownBudget in g0a).
const smokeBudget = 4 * time.Minute

// TestM01Smoke makes the call of g0run m01.
func TestM01Smoke(t *testing.T) { smoke(t, "m01") }

// TestPortBlockSmoke makes the call of g0run portblock. It needs the
// nft-helper image and _output/bin/nftclock too.
func TestPortBlockSmoke(t *testing.T) { smoke(t, "portblock") }

// smoke runs g0run's command cmd on the runtime CONTAINER_RUNTIME names,
// podman by default, with its run directory under _output/g0a/ in the
// repository, and checks it.
func smoke(t *testing.T, cmd string) {
	t.Helper()
	// go test -timeout ends the binary without g0run's teardown; a SIGINT
	// before it lets g0run tear down as on a Ctrl-C.
	if deadline, ok := t.Deadline(); ok {
		left := time.Until(deadline)
		if left <= smokeBudget {
			t.Fatalf("go test -timeout leaves %v, not over the %v that g0run may need to tear a run down", left.Round(time.Second), smokeBudget)
		}
		timer := time.AfterFunc(left-smokeBudget, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
		defer timer.Stop()
	}
	// From the repository root, as make smoke-g0a runs g0run: it reads the
	// build records under _output/images there.
	root := repoRoot(t)
	t.Chdir(root)
	var stdout, stderr strings.Builder
	code := Run([]string{cmd, "-out-root", filepath.Join(root, "_output/g0a")}, &stdout, &stderr)
	dir, report, _ := strings.Cut(stdout.String(), "\n")
	t.Logf("run directory %s", dir)
	if code != 0 {
		t.Errorf("g0run %s exit %d\nstderr:\n%s\nsmoke.txt:\n%s", cmd, code, stderr.String(), report)
	}
	if dir == "" {
		t.FailNow()
	}
	if f, err := os.Open(filepath.Join(dir, "run.json")); err != nil {
		t.Error(err)
	} else {
		_, err := runjson.Decode(f)
		_ = f.Close()
		if err != nil {
			t.Errorf("run.json: %v", err)
		}
	}

	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.UseInstance(os.Getenv("DRAVOIP_PODMAN_ROOT"), os.Getenv("DRAVOIP_PODMAN_RUNROOT")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	cs, ns, err := rt.Owned(ctx, "io.dravoip.tool=g0run")
	cancel()
	if err != nil || len(cs)+len(ns) > 0 {
		t.Errorf("left behind: containers %q, networks %q (%v)", cs, ns, err)
	}
	pid := capturePID(t, filepath.Join(dir, "capture/tcpdump.stderr"))
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill(%d, 0) = %v, want ESRCH: tcpdump is still there", pid, err)
	}
}

// repoRoot is the nearest directory above the test's with a go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// capturePID reads the pid that the capture wrapper printed first.
func capturePID(t *testing.T, stderr string) int {
	t.Helper()
	f, err := os.Open(stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Scan()
	v, ok := strings.CutPrefix(sc.Text(), "pid ")
	pid, err := strconv.Atoi(v)
	if !ok || err != nil || pid <= 1 {
		t.Fatalf("%s starts with %q, not a pid", stderr, sc.Text())
	}
	return pid
}
