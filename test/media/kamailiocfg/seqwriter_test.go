//go:build g0a && linux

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

package kamailiocfg_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// controllerUID is voip-controller's runAsUser in the chart.
const controllerUID = "65532"

// ctlAs runs kamcmd in the Kamailio image as uid, or as the caller, the
// owner of Kamailio's ctl socket, for an empty uid. It returns kamcmd's
// output and error.
func (k *g2) ctlAs(uid string, cmd ...string) ([]byte, error) {
	args := []string{"run", "--rm", "--pull=never", "--network", "none",
		"--name", fmt.Sprintf("%skamcmd-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano()),
		"--label", "io.dravoip.tool=sequence-test", "-v", k.ctl + ":/run/kamailio"}
	if uid != "" {
		args = append(args, "--user", uid+":"+uid)
	}
	args = append(args, "--entrypoint", "kamcmd", kamailiocfg.Image, "-s", "unix:/run/kamailio/kamailio_ctl")
	out, stderr, err := k.rt.Cmd(k.t.Context(), append(args, cmd...)...)
	return append(out, stderr...), err
}

// TestSequenceSecondWriter is sequence 7 of #2948: around an Apply of set
// 7, a second executor starts on the executor's directory, and
// voip-controller's UID writes set 7's key over Kamailio's ctl socket. The
// flock refuses the first, the socket's mode the second, and Kamailio
// keeps the executor's state.
func TestSequenceSecondWriter(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	// The chart's emptyDir lets every UID in the Pod reach the socket: its mode decides.
	if err := os.Chmod(k.ctl, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := k.ctlAs("", "core.uptime"); err != nil {
		t.Fatalf("kamcmd as the socket's owner: %v\n%s", err, out)
	}
	a, l := seqAPI(b)
	dir := t.TempDir()
	kube := l.kube()
	e := seqExecutor(t, dir, c, db, kube, l)
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		faults := delays(t, rng)
		newest := a.set.Spec
		newest.Revision++
		newest.Candidate = run%2 == 0
		want := candKey(newest)

		var wg sync.WaitGroup
		var second error
		var out []byte
		var write error
		wg.Go(func() {
			time.Sleep(pause(rng, 20*time.Millisecond)) //nolint:forbidigo // the run's random timing
			s, err := executor.Open(dir, c, db, kube)
			if err == nil {
				_ = s.Close()
			}
			second = err
		})
		wrng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		wg.Go(func() {
			time.Sleep(pause(wrng, 20*time.Millisecond)) //nolint:forbidigo // the run's random timing
			out, write = k.ctlAs(controllerUID, "htable.sets", "cand", "s:7", "s:1:1:claim-x:"+testEpoch)
		})
		l.change(func(a *api) { a.set.Spec = newest })
		err := e.Apply(t.Context(), 7)
		wg.Wait()
		if err != nil {
			t.Errorf("seed %d run %d: Apply of revision %d: %v", seed, run, newest.Revision, err)
		}
		if second == nil {
			t.Errorf("seed %d run %d: a second executor opened the executor's directory", seed, run)
		}
		if write == nil || !strings.Contains(string(out), "Permission denied") {
			t.Errorf("seed %d run %d: kamcmd as uid %s: %v\n%s\nwant the socket refused", seed, run, controllerUID, write, out)
		}
		if got := k.value("cand", 7); got != want {
			t.Errorf("seed %d run %d: cand 7 holds %q, want the executor's %q", seed, run, got, want)
		}
		wantDelays(t, faults, fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck)
		if errs := k.logErrors(&seen, run == runs-1); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
}
