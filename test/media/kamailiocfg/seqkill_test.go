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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// killedApply is what the child of TestSequenceKilledApply applies.
type killedApply struct {
	Dir, Ctl, DB, Faults string
	Term                 v1alpha1.ControlTerm
	Set                  v1alpha1.SetAuthority
	Hold                 string
}

// heldCtl holds its executor at the write of set 7's key in cand, before
// the write or after it, until the process is killed.
type heldCtl struct {
	executor.Ctl
	hold string
}

func (c heldCtl) Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error) {
	if c.hold == "" || method != "htable.sets" || len(params) != 3 || params[0] != "cand" || params[1] != "7" {
		return c.Ctl.Call(ctx, method, params...)
	}
	if c.hold == "after" {
		if _, err := c.Ctl.Call(ctx, method, params...); err != nil {
			return nil, err
		}
	}
	fmt.Println("holding")
	time.Sleep(time.Minute) //nolint:forbidigo // the parent kills it
	return nil, errors.New("not killed within a minute")
}

// TestSequenceKilledApply is sequence 8 of #2948: an executor process
// gets SIGKILL while it applies set 7, in turn just before its write to
// Kamailio, just after it and at a random time. The next executor on its
// directory applies the set, and Kamailio ends with it.
func TestSequenceKilledApply(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	dir := t.TempDir()
	kube := l.kube()
	if err := seqExecutor(t, dir, c, db, kube, l).Close(); err != nil {
		t.Fatal(err)
	}
	// The random kill should land in the apply, which takes about 2 ms, and
	// up to 40 ms more with the delays.
	limit := 2 * time.Millisecond
	if withFaults {
		limit = 20 * time.Millisecond
	}
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		a.set.Spec.Revision++
		a.set.Spec.Candidate = run%2 == 0
		hold := []string{"before", "after", ""}[run%3]
		job, err := json.Marshal(killedApply{Hold: hold, Dir: dir, Ctl: filepath.Join(k.ctl, "kamailio_ctl"), DB: db.URL, Faults: delays(t, rng), Term: a.term, Set: a.set})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestSequenceKilledApplyChild$")
		cmd.Env = append(os.Environ(), "DRAVOIP_SEQ_KILLED_APPLY="+string(job))
		var stdout, stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// The child prints a line once it is about to apply, and one when it
		// holds. A test's failure goes to stdout too.
		tee := io.TeeReader(out, &stdout)
		lines := bufio.NewScanner(tee)
		ready := lines.Scan() && lines.Text() == "applying"
		if ready && hold != "" {
			ready = lines.Scan() && lines.Text() == "holding"
		} else if ready {
			time.Sleep(pause(rng, limit)) //nolint:forbidigo // the run's random timing
		}
		_ = cmd.Process.Kill()
		_, _ = io.Copy(io.Discard, tee)
		err = cmd.Wait()
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ready || err != nil && (!ok || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL) {
			t.Fatalf("seed %d run %d, hold %q: child: %v\n%s%s", seed, run, hold, err, stdout.Bytes(), stderr.Bytes())
		}
		if hold == "" {
			t.Logf("run %d: the child had exited before the kill: %t", run, err == nil)
		} else {
			var left executor.Record
			b, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err := errors.Join(err, json.Unmarshal(b, &left)); err != nil || !left.Sets[7].Pending {
				t.Errorf("seed %d run %d: the killed executor left %+v, %v; want set 7 pending", seed, run, left.Sets[7], err)
			}
		}

		e, err := executor.Open(dir, c, db, kube)
		if err != nil {
			t.Fatal(err)
		}
		err = errors.Join(e.Fence(t.Context()), e.Apply(t.Context(), 7))
		r, lerr := e.Load()
		if err := errors.Join(err, e.Close()); err != nil || lerr != nil || r.Sets[7].Revision != a.set.Spec.Revision || r.Sets[7].Pending ||
			k.value("cand", 7) != candKey(a.set.Spec) {
			t.Errorf("seed %d run %d: next executor: %v; record of set 7 %+v, %v; cand 7 %q; want revision %d applied",
				seed, run, err, r.Sets[7], lerr, k.value("cand", 7), a.set.Spec.Revision)
		}
		// Kamailio logs these two lines when the kill came before its reply.
		errs := slices.DeleteFunc(k.logErrors(&seen, run == runs-1), func(l string) bool {
			return strings.HasSuffix(l, " tsend_datagram_ev: failed to send: (32) Broken pipe\n") ||
				strings.HasSuffix(l, " rpc_send: send failed\n")
		})
		if len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
}

// TestSequenceKilledApplyChild applies the set that DRAVOIP_SEQ_KILLED_APPLY
// gives, as TestSequenceKilledApply's executor process.
func TestSequenceKilledApplyChild(t *testing.T) {
	s := os.Getenv("DRAVOIP_SEQ_KILLED_APPLY")
	if s == "" {
		t.Skip("run by TestSequenceKilledApply")
	}
	var job killedApply
	if err := json.Unmarshal([]byte(s), &job); err != nil {
		t.Fatal(err)
	}
	fault.SetDir(job.Faults)
	a := &api{term: job.Term, set: job.Set}
	e, err := executor.Open(job.Dir, heldCtl{Ctl: &binrpc.Socket{Path: job.Ctl}, hold: job.Hold}, &executor.Postgres{URL: job.DB},
		executor.Kube{Term: a.term.Name, ControlTerms: terms{a}, SetAuthorities: sets{a}, RelayEpochs: registrable(job.Set),
			EndpointOwnerships: owned("127.0.0.1", authorities{job.Set}), Warn: event, Note: event})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("applying")
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
}
