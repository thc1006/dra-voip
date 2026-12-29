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
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// noFaults holds no faults.json: the executor's points stay quiet.
const noFaults = "/nonexistent/dravoip-kamailiocfg-test"

func init() { fault.SetDir(noFaults) }

// withFaults is set in a build with the dravoip_faults tag.
var withFaults bool

// seqRuns returns how many runs a sequence makes, DRAVOIP_SEQ_RUNS or runs,
// and the seed of their timing, DRAVOIP_SEQ_SEED or the clock's.
func seqRuns(t *testing.T, runs int) (int, uint64) {
	t.Helper()
	seed := uint64(time.Now().UnixNano())
	if s := os.Getenv("DRAVOIP_SEQ_RUNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			t.Fatalf("DRAVOIP_SEQ_RUNS=%q, want a count", s)
		}
		runs = n
	}
	if s := os.Getenv("DRAVOIP_SEQ_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("DRAVOIP_SEQ_SEED=%q: %v", s, err)
		}
		seed = n
	}
	t.Logf("repeat this timing with DRAVOIP_SEQ_RUNS=%d DRAVOIP_SEQ_SEED=%d", runs, seed)
	return runs, seed
}

// pause returns a wait of up to limit, drawn from rng.
func pause(rng *rand.Rand, limit time.Duration) time.Duration {
	return time.Duration(rng.Int64N(int64(limit)))
}

// delays writes a faults.json that delays each of the executor's points by
// up to 20 ms, drawn from rng, for the rest of the run. Without the
// dravoip_faults tag the points do nothing. It returns the directory of
// the faults.json.
func delays(t *testing.T, rng *rand.Rand) string {
	t.Helper()
	var entries []string
	for _, p := range []string{fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck, fault.ExecutorFenceBeforeAck} {
		entries = append(entries, fmt.Sprintf(`{"point":%q,"action":"delay","delay":%q,"count":1000000}`, p, pause(rng, 20*time.Millisecond)))
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte("["+strings.Join(entries, ",")+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	fault.SetDir(dir)
	t.Cleanup(func() { fault.SetDir(noFaults) })
	return dir
}

// wantDelays checks that the executor waited at each of points since delays
// returned dir. Without the dravoip_faults tag it checks nothing.
func wantDelays(t *testing.T, dir string, points ...string) {
	t.Helper()
	if !withFaults {
		return
	}
	b, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	for _, p := range points {
		if !strings.Contains(string(b), p+" delay\n") {
			t.Errorf("fault-hits.log %q, %v; want a delay at %s", b, err, p)
		}
	}
}

// seqKamailio starts g2.cfg with rows in its set database, not in parallel:
// a sequence sets the process's fault directory. It returns Kamailio, a
// ctl client for the executor and the set database.
func seqKamailio(t *testing.T, rows string) (*g2, *binrpc.Client, *executor.Postgres) {
	t.Helper()
	k := startSerial(t, kamailio.G2, uaList, rows)
	c, err := binrpc.Dial(t.Context(), filepath.Join(k.ctl, "kamailio_ctl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	waitRTPEngine(t, c)
	return k, c, &executor.Postgres{URL: "postgres://kamailio@127.0.0.1:" + k.spec.Env["PGPORT"] + "/kamailio"}
}

// logErrors returns the ERROR, CRITICAL and ALERT lines of Kamailio's log
// past the first seen lines, and moves seen past them. After the last run
// it first waits for late lines, which an earlier run leaves to the next.
func (k *g2) logErrors(seen *int, last bool) []string {
	k.t.Helper()
	if last {
		time.Sleep(500 * time.Millisecond) //nolint:forbidigo // nothing tells that the log is complete
	}
	b, ok := k.rt.Followed(k.name)
	if !ok {
		k.t.Fatalf("no log stream of %s", k.name)
	}
	var errs []string
	n := 0
	for l := range strings.Lines(string(b)) {
		if n++; n > *seen && (strings.Contains(l, " ERROR: ") || strings.Contains(l, " CRITICAL: ") || strings.Contains(l, " ALERT: ")) {
			errs = append(errs, l)
		}
	}
	*seen = n
	return errs
}

// lockedAPI is api for a leader and an executor that use it at once. It
// keeps the specs of set 7 that the executor read, and the ControlTerm's
// term it read last. The next lost fenceAck writes fail, after the API took
// them when lostApplied is set.
type lockedAPI struct {
	mu          sync.Mutex
	a           *api
	read        []v1alpha1.SetAuthoritySpec
	readTerm    int64
	lost        int
	lostApplied bool
}

// change runs f on the API.
func (l *lockedAPI) change(f func(*api)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(l.a)
}

// readsAgain reports whether the executor reads s from now on, within 10 s.
func (l *lockedAPI) readsAgain(s v1alpha1.SetAuthoritySpec) bool {
	l.change(func(*api) { l.read = nil })
	return eventually(func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return slices.Contains(l.read, s)
	})
}

// kube is the API as the executor uses it.
func (l *lockedAPI) kube() executor.Kube {
	return executor.Kube{Term: "kamailio-0", ControlTerms: lockedTerms{l}, SetAuthorities: lockedSets{l},
		RelayEpochs:        registrable(v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: 7, ClaimUID: "claim-1", Epoch: testEpoch}}),
		EndpointOwnerships: owned("127.0.0.1", authorities{{Spec: v1alpha1.SetAuthoritySpec{SetID: 7}}}), Warn: event, Note: event}
}

type lockedTerms struct{ *lockedAPI }

func (l lockedTerms) Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.readTerm = l.a.term.Spec.Term
	return terms{l.a}.Get(ctx, name)
}

func (l lockedTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost > 0 && ct.Status.FenceAck != l.a.term.Status.FenceAck {
		l.lost--
		if l.lostApplied {
			l.a.term.Status = ct.Status
		}
		return nil, errors.New("the fenceAck's reply was lost")
	}
	return terms{l.a}.UpdateStatus(ctx, ct)
}

type lockedSets struct{ *lockedAPI }

func (l lockedSets) Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.read = append(l.read, l.a.set.Spec)
	return sets{l.a}.Get(ctx, name)
}

func (l lockedSets) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sets{l.a}.List(ctx, opts)
}

func (l lockedSets) UpdateStatus(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sets{l.a}.UpdateStatus(ctx, sa)
}

// write is a value of set 7's key in cand, and the ControlTerm's term that
// the executor had read last when it wrote it.
type write struct {
	value string
	term  int64
}

// tracedCtl keeps the executor's writes to set 7's key in cand.
type tracedCtl struct {
	executor.Ctl
	l     *lockedAPI
	mu    sync.Mutex
	wrote []write
}

func (c *tracedCtl) Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error) {
	if method == "htable.sets" && len(params) == 3 && params[0] == "cand" && params[1] == "7" {
		w := write{value: fmt.Sprint(params[2])}
		c.l.change(func(*api) { w.term = c.l.readTerm })
		c.mu.Lock()
		c.wrote = append(c.wrote, w)
		c.mu.Unlock()
	}
	return c.Ctl.Call(ctx, method, params...)
}

// seqAPI returns the API of a sequence: its ControlTerm at term 0, and set
// 7 with member b at revision 1 of term 1, no candidate.
func seqAPI(b *ngBackend) (*api, *lockedAPI) {
	a := &api{
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}},
		set: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: v1alpha1.SetAuthoritySpec{
			SetID: 7, Member: "udp:" + b.addr, Revision: 1, Term: 1, ClaimUID: "claim-1", Epoch: testEpoch, Available: true}},
	}
	return a, &lockedAPI{a: a}
}

// seqExecutor opens an executor in dir that l's leader fences to term 1,
// and applies set 7.
func seqExecutor(t *testing.T, dir string, c executor.Ctl, db executor.Database, kube executor.Kube, l *lockedAPI) *executor.Executor {
	t.Helper()
	e, err := executor.Open(dir, c, db, kube)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	// A new record waits for the leader to raise the term from 0.
	_ = e.Fence(t.Context())
	l.change(func(a *api) { a.term.Spec.Term = 1 })
	if err := errors.Join(e.Fence(t.Context()), e.Apply(t.Context(), 7)); err != nil {
		t.Fatal(err)
	}
	return e
}

// candKey is set 7's key in cand once s is applied.
func candKey(s v1alpha1.SetAuthoritySpec) string {
	cand := 0
	if s.Candidate {
		cand = 1
	}
	return fmt.Sprintf("%d:%d:%s:%s", s.Revision, cand, s.ClaimUID, s.Epoch)
}

// TestSequenceStaleSpec is sequence 4 of #2948: once a revision is applied,
// its older revision, the same revision with other content and an identical
// resend come in a random order while the executor applies set 7. Kamailio
// gets none of them, and keeps the applied revision.
func TestSequenceStaleSpec(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	ctl := &tracedCtl{Ctl: c, l: l}
	e := seqExecutor(t, t.TempDir(), ctl, db, l.kube(), l)
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		dir := delays(t, rng)
		var newest, old v1alpha1.SetAuthoritySpec
		l.change(func(a *api) {
			old = a.set.Spec
			newest = old
			newest.Revision++
			newest.Candidate = run%2 == 0
			a.set.Spec = newest
		})
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatalf("seed %d run %d: Apply of revision %d: %v", seed, run, newest.Revision, err)
		}
		other := newest
		other.ClaimUID, other.Candidate = "claim-other", false
		specs := []v1alpha1.SetAuthoritySpec{old, other, newest}
		rng.Shuffle(len(specs), func(i, j int) { specs[i], specs[j] = specs[j], specs[i] })

		ctl.mu.Lock()
		ctl.wrote = nil
		ctl.mu.Unlock()
		done := make(chan struct{})
		var wg sync.WaitGroup
		erng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		wg.Go(func() {
			for {
				// Refusals are expected; Kamailio's key shows what was applied.
				_ = e.Apply(t.Context(), 7)
				select {
				case <-done:
					return
				case <-time.After(pause(erng, 3*time.Millisecond)):
				}
			}
		})
		for _, s := range specs {
			time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
			l.change(func(a *api) { a.set.Spec = s })
			if !l.readsAgain(s) {
				t.Errorf("seed %d run %d: the executor did not read %+v within 10 s", seed, run, s)
			}
		}
		close(done)
		wg.Wait()
		l.change(func(a *api) { a.set.Spec = newest })
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Errorf("seed %d run %d: Apply of the newest revision again: %v", seed, run, err)
		}

		want := candKey(newest)
		r, err := e.Load()
		got := r.Sets[7]
		if err != nil || got.Revision != newest.Revision || got.Pending || !strings.Contains(got.Content, `"claimUID":"claim-1"`) ||
			len(ctl.wrote) != 0 || k.value("cand", 7) != want || a.set.Status.ReadBack != "Matched" {
			t.Errorf("seed %d run %d: record of set 7 %+v, %v; cand 7 written %v, holds %q; status %+v; want revision %d alone, %q",
				seed, run, got, err, ctl.wrote, k.value("cand", 7), a.set.Status, newest.Revision, want)
		}
		wantDelays(t, dir, fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck)
		if errs := k.logErrors(&seen, run == runs-1); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
}
