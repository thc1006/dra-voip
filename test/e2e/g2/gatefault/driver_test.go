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

package gatefault

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubs are commands on the driver's PATH. podman unshare runs its
// command below a child of its own, as the real one does, so the exit's
// stop of the background PID does not reach tcpdump.
var stubs = map[string]string{
	"podman":  "#!/bin/sh\nshift\nsh -c '\"$@\" & wait' _ \"$@\" &\nwait\n",
	"nsenter": "#!/bin/sh\nwhile [ \"$1\" != -n ]; do shift; done\nshift\nexec \"$@\"\n",
	// A background job ignores SIGINT, so bash could not trap it; tcpdump
	// sets its own handler, as perl does here.
	"tcpdump": "#!/usr/bin/perl\n$| = 1;\n$SIG{INT} = sub { print STDERR \"0 packets captured\\n\"; exit 0 };\nprint STDERR \"listening on lo\\n\";\nsleep 1 while 1;\n",
}

// A run that fails after starting a capture stops its tcpdump on the way
// out.
func TestCaptureStoppedOnExit(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, out := t.TempDir(), t.TempDir()
	for name, s := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
trap drv_exit EXIT
worker=w runtime=echo
capture c.txt lo -A udp
fail "an early way out"`
	cmd := exec.Command("bash", "-c", script, "capture", repo, out)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "an early way out") {
		t.Fatalf("driver = %v, want the fail:\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "c.txt.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(5*time.Second)
	defer tick.Stop()
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		select {
		case <-deadline:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("tcpdump %d still runs after the driver exited", pid)
		case <-tick.C:
		}
	}
}

// The run disarms R, then removes the release files; the exit's disarm
// must not create them again.
func TestDisarmOnce(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/gatefault.sh" "$2"
r_sh() { echo "$1" >>"$out/r_sh"; }
echo '[{"point": "gate/offer-admitted", "action": "pause", "file": "/var/lib/dra-voip/journal/release-gate-offer-admitted", "count": 1}]' >"$out/faults.json"
disarm
disarm`
	if b, err := exec.Command("bash", "-c", script, "disarm", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("disarm: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "r_sh"))
	if err != nil || strings.Count(string(b), "release-gate-offer-admitted") != 1 {
		t.Errorf("R's node got %q, %v; want one release", b, err)
	}
}
