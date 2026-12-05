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

package g0a

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestM01Smoke runs the M01 call on rootless podman and checks it. The run
// directory stays under _output/g0a/ in the repository.
func TestM01Smoke(t *testing.T) {
	want, err := minAvailable(os.Getenv("DRAVOIP_MIN_AVAILABLE_GIB"))
	if err != nil {
		t.Fatal(err)
	}
	if avail := memAvailable(t); avail <= want {
		t.Fatalf("MemAvailable is %d GiB, want over %d (DRAVOIP_MIN_AVAILABLE_GIB)", avail>>30, want>>30)
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	runID := NewRunID()
	dir := filepath.Join(repoRoot(t), "_output/g0a", runID)
	t.Logf("run directory %s", dir)
	c := Call{"ua-a", "ua-b", 20 * time.Second}
	// Ctrl-C on make, or the coming go test -timeout, cancels the run,
	// which still tears down.
	deadline, ok := t.Deadline()
	ctx, cancel := runContext(t.Context(), deadline, ok)
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	err = RunM01(ctx, rt, DefaultTcpdump(), dir, runID, c)
	stop()
	cancel()
	if err != nil {
		t.Error(err)
	}

	checks := Analyze(dir, topology.G0a(), c)
	var b bytes.Buffer
	_ = WriteReport(&b, checks) // a bytes.Buffer does not fail
	if err := os.WriteFile(filepath.Join(dir, "smoke.txt"), b.Bytes(), 0o644); err != nil {
		t.Error(err)
	}
	if len(failed(checks)) > 0 {
		t.Errorf("smoke.txt:\n%s", b.String())
	}

	ctx, cancel = context.WithTimeout(t.Context(), ownedTimeout)
	cs, ns, err := rt.Owned(ctx, toolLabel+"="+toolName)
	cancel()
	if err != nil || len(cs)+len(ns) > 0 {
		t.Errorf("left behind: containers %q, networks %q (%v)", cs, ns, err)
	}
	pid := capturePID(t, filepath.Join(dir, "capture/tcpdump.stderr"))
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill(%d, 0) = %v, want ESRCH: tcpdump is still there", pid, err)
	}
}

func memAvailable(t *testing.T) int64 {
	t.Helper()
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemAvailable:" && f[2] == "kB" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return kb << 10
		}
	}
	t.Fatal("no MemAvailable in /proc/meminfo")
	return 0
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
