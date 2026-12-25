//go:build dravoip_faults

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

package node

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
)

// A confirm that stops at confirm/before-write has written nothing, and
// the next one confirms.
func TestConfirmStopsBeforeWrite(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	failOnce(t, fault.ConfirmBeforeWrite)
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want %s", r, authority.Unavailable)
	}
	if b, e := tn.block(t), tn.epochOf(t, epoch); b.State != "Starting" || e.Confirmed {
		t.Errorf("block %s, epoch confirmed %v; want Starting, not confirmed", b.State, e.Confirmed)
	}
	if r := tn.confirm(os.Getpid(), epoch); r.Result != authority.OK || tn.block(t).State != "Serving" {
		t.Errorf("second confirm: reply %+v, block %s; want OK, Serving", r, tn.block(t).State)
	}
}

// A kill at confirm/before-write ends dra-voip-node during a ConfirmStart
// and logs the hit.
func TestConfirmKilledBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	faults := `[{"point":"` + fault.ConfirmBeforeWrite + `","action":"kill","count":1}]`
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConfirmKilledChild$")
	// The child's own TempDirs outlive its kill; this test removes them.
	tmp := t.TempDir()
	cmd.Env = append(os.Environ(), "DRAVOIP_CONFIRM_CHILD="+dir, "TMPDIR="+tmp, "GOTMPDIR="+tmp)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("child was not killed: %v\n%s", err, out)
	}
	hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if want := fault.ConfirmBeforeWrite + " kill\n"; err != nil || string(hits) != want {
		t.Errorf("fault-hits.log %q, %v; want %q", hits, err, want)
	}
}

func TestConfirmKilledChild(t *testing.T) {
	dir := os.Getenv("DRAVOIP_CONFIRM_CHILD")
	if dir == "" {
		t.Skip("run by TestConfirmKilledBeforeWrite")
	}
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	setVar(t, &fault.Dir, dir)
	r := tn.confirm(os.Getpid(), epoch)
	t.Fatalf("not killed: reply %+v", r)
}
