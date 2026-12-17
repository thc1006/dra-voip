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

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestVAD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got []string
	var fail error
	dropped := 0
	vadRun = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, _ topology.Topology, dir, runID string, c g0a.Call, talk time.Duration) (g0a.Session, error) {
		got = append(got, dir, runID, c.Caller+" "+c.Callee+" "+c.Duration.String(), talk.String())
		writeCapture(t, dir, rtpCapture(t, 0), 2, dropped)
		return g0a.Session{}, fail
	}
	t.Cleanup(func() { vadRun = g0a.RunVAD })
	root := t.TempDir()
	code, stdout, stderr := run2("vad", "-out-root", root, "-duration", "60s", "-talk", "3s")
	if code != 0 || len(got) != 4 || stdout != got[0]+"\n" || filepath.Dir(got[0]) != root || filepath.Base(got[0]) != got[1] || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q, run %q; want 0 and a run under %s", code, stdout, stderr, got, root)
	}
	if want := []string{"ua-a ua-b 1m0s", "3s"}; len(got) == 4 && (got[2] != want[0] || got[3] != want[1]) {
		t.Errorf("ran %q, want %q", got[2:], want)
	}
	dropped = 2
	if code, _, stderr := run2("vad", "-out-root", root); code != 1 || !strings.Contains(stderr, "g0run vad: tcpdump kernel drop count is 2") {
		t.Errorf("lossy capture: exit %d, stderr %q; want 1 and the drops", code, stderr)
	}
	dropped = 0
	fail = errors.New("no capture")
	if code, _, stderr := run2("vad", "-out-root", root); code != 1 || !strings.Contains(stderr, "g0run vad: no capture") {
		t.Errorf("failed run: exit %d, stderr %q; want 1 and the error", code, stderr)
	}
	if want := []string{"ua-a ua-b 2m0s", "2s"}; got[10] != want[0] || got[11] != want[1] {
		t.Errorf("defaults ran %q, want %q", got[10:], want)
	}
	for _, args := range [][]string{{"vad"}, {"vad", "-out-root", root, "extra"}, {"vad", "-out-root", root, "-talk", "x"}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run vad -out-root DIR") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}

func TestVADLocked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Held as another G0a run holds it.
	f, err := os.OpenFile(filepath.Join(home, ".dra-voip-g0run.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	old := cli.LockWait
	cli.LockWait = 300 * time.Millisecond
	t.Cleanup(func() { cli.LockWait = old; vadRun = g0a.RunVAD })
	ran := false
	vadRun = func(context.Context, *containers.Runtime, g0a.Tcpdump, topology.Topology, string, string, g0a.Call, time.Duration) (g0a.Session, error) {
		ran = true
		return g0a.Session{}, nil
	}
	code, stdout, stderr := run2("vad", "-out-root", t.TempDir())
	if code != 1 || ran || stdout != "" || !strings.Contains(stderr, "holds the run lock; waiting up to 300ms") {
		t.Errorf("exit %d, ran %v, stdout %q, stderr %q; want 1, no run and a wait of 300ms for the lock's holder", code, ran, stdout, stderr)
	}
}
