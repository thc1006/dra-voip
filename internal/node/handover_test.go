//go:build linux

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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func init() {
	handoverTimes.ask, handoverTimes.poll = 10*time.Millisecond, 20*time.Millisecond
	handoverTimes.yielded, handoverTimes.failed = 200*time.Millisecond, time.Second
}

// testHandover returns the Handover of a Pod whose requests go to socket.
func testHandover(t *testing.T, pod, socket string) Handover {
	return Handover{PodUID: pod, Dir: t.TempDir(), Socket: socket}
}

// handoverSocket returns a path short enough for a unix socket.
func handoverSocket(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "dv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return filepath.Join(d, "handover")
}

func opened(t *testing.T, c Handover) *handover {
	t.Helper()
	h, err := openHandover(c)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A holder yields to a Pod once, also after its own restart, and never to
// itself or to a request without a Pod.
func TestHandoverAnswers(t *testing.T) {
	socket := handoverSocket(t)
	c := testHandover(t, "old", socket)
	// The first holder finds the socket file of one that crashed.
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	for _, step := range []struct{ pod, want string }{
		{"", ""}, {"old", "refused"}, {"new", "yield"}, {"new", "refused"}, {"newer", "yield"}, {"new", "refused"},
	} {
		h := opened(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		var yielded string
		done := make(chan error, 1)
		go func() { done <- h.serve(ctx, func(pod string) { yielded = pod }) }()
		asker := &handover{Handover: Handover{PodUID: step.pod, Socket: socket}}
		// Only root may ask.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			fi, err := os.Stat(socket)
			if err == nil && fi.Mode().Perm() == 0o600 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("socket %v, %v after 10 s, want mode 0600", fi, err)
			}
		}
		got := asker.ask()
		if got != "yield" {
			cancel()
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		cancel()
		if got != step.want || (yielded == step.pod) != (step.want == "yield") && step.pod != "" {
			t.Errorf("request of %q: answer %q, yielded to %q; want %q", step.pod, got, yielded, step.want)
		}
		if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after serve: socket %v, want none", err)
		}
	}
}

// failingListener fails its first Accepts, one with each of errs.
type failingListener struct {
	net.Listener
	errs []error
}

func (l *failingListener) Accept() (net.Conn, error) {
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		return nil, err
	}
	return l.Listener.Accept()
}

// A holder whose Accept failed waits before each new try, and still yields
// to the next Pod that asks.
func TestHandoverAcceptFails(t *testing.T) {
	socket := handoverSocket(t)
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	h := opened(t, testHandover(t, "old", socket))
	yielded := make(chan string, 1)
	start := time.Now()
	go h.accept(t.Context(), &failingListener{l, []error{syscall.EMFILE, syscall.EMFILE}}, func(pod string) { yielded <- pod })
	if got := (&handover{Handover: Handover{PodUID: "new", Socket: socket}}).ask(); got != "yield" {
		t.Fatalf("answer %q after two failed Accepts, want yield", got)
	}
	if d := time.Since(start); d < 2*handoverTimes.poll {
		t.Errorf("yielded %v after two failed Accepts, want at least %v", d, 2*handoverTimes.poll)
	}
	if pod := <-yielded; pod != "new" {
		t.Errorf("yielded to %q, want new", pod)
	}
}

// recordAt is a connection that keeps the record on disk at the answer.
type recordAt struct {
	net.Conn
	dir string
	rec handoverRecord
}

func (c *recordAt) Write(b []byte) (int, error) {
	if h, err := openHandover(Handover{Dir: c.dir}); err == nil {
		c.rec = h.rec
	}
	return c.Conn.Write(b)
}

// The yield is on disk before the answer, and without that there is none.
func TestHandoverRecordsYieldFirst(t *testing.T) {
	for _, c := range []struct{ dir, want string }{{t.TempDir(), "yield"}, {filepath.Join(t.TempDir(), "gone"), "refused"}} {
		asker, holder := net.Pipe()
		answer := make(chan string, 1)
		go func() {
			_, _ = fmt.Fprintln(asker, "new")
			b, _ := io.ReadAll(asker)
			answer <- strings.TrimSpace(string(b))
		}()
		conn := &recordAt{Conn: holder, dir: c.dir}
		_, ok := opened(t, Handover{PodUID: "old", Dir: c.dir}).answer(conn)
		_ = holder.Close()
		if got, yields := <-answer, c.want == "yield"; got != c.want || ok != yields || slices.Contains(conn.rec.YieldedTo, "new") != yields {
			t.Errorf("answer %q, yields %v, record %+v; want %q", got, ok, conn.rec, c.want)
		}
	}
}

// How long a Pod waits before its first try, and whether it asks.
func TestHandoverLock(t *testing.T) {
	for _, c := range []struct {
		record string
		first  time.Duration
		asks   bool
		phase  string // with the lock
	}{
		{"", 0, true, phaseHolding},
		{`{"phase":"ready"}`, 0, false, phaseReady},
		{`{"phase":"yielded","yieldedTo":["new"]}`, handoverTimes.yielded, false, phaseHolding},
		{`{"phase":"holding"}`, handoverTimes.failed, false, phaseHolding},
		{`{"pha`, handoverTimes.failed, false, phaseHolding},
	} {
		t.Run(c.record, func(t *testing.T) {
			socket := handoverSocket(t)
			l, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			asked := make(chan struct{}, 1)
			go func() {
				if c, err := l.Accept(); err == nil {
					asked <- struct{}{}
					_ = c.Close()
				}
			}()
			hc := testHandover(t, "pod", socket)
			if c.record != "" {
				if err := os.WriteFile(filepath.Join(hc.Dir, "handover.json"), []byte(c.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h := opened(t, hc)
			start, tries := time.Now(), 0
			var first time.Duration
			_, err = h.lock(t.Context(), func() (*state.Lock, error) {
				if tries++; tries == 1 {
					first = time.Since(start)
				}
				if tries < 5 {
					return nil, syscall.EADDRINUSE
				}
				return &state.Lock{}, nil
			})
			if err != nil || first < c.first || tries != 5 || (len(asked) == 1) != c.asks {
				t.Errorf("lock: %v after %d tries, the first after %s, asked %d; want 5, %s, %v", err, tries, first, len(asked), c.first, c.asks)
			}
			if got := opened(t, hc).rec; got.Phase != c.phase || got.Asked != c.asks || h.asked != c.asks {
				t.Errorf("on disk %+v, asked %v; want phase %q, asked %v", got, h.asked, c.phase, c.asks)
			}
		})
	}
}

// That a Pod asked outlives its container, until it is ready.
func TestHandoverAskedKept(t *testing.T) {
	hc := testHandover(t, "pod", handoverSocket(t))
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := opened(t, hc).lock(ctx, func() (*state.Lock, error) { cancel(); return nil, syscall.EADDRINUSE }); !errors.Is(err, errStoppedWaiting) {
		t.Fatal(err)
	}
	h := opened(t, hc)
	if _, err := h.lock(t.Context(), func() (*state.Lock, error) { return &state.Lock{}, nil }); err != nil || !h.asked {
		t.Errorf("in the next container: lock %v, asked %v; want true", err, h.asked)
	}
	if err := h.set(phaseReady); err != nil || opened(t, hc).rec.Asked {
		t.Errorf("once ready: %v, asked %v; want false", err, h.rec.Asked)
	}
}

// A Pod stands by from a yield while it was ready until it is ready again,
// but not longer than 5 minutes after it got the lock back.
func TestStandsBy(t *testing.T) {
	for _, c := range []struct {
		record string
		age    time.Duration
		want   bool
	}{
		{"", 0, false},
		{`{"phase":"holding"}`, 0, false},
		{`{"phase":"ready"}`, 0, false},
		{`{"phase":"yielded"}`, 0, false},
		{`{"phase":"yielded","standby":true}`, time.Hour, true},
		{`{"phase":"holding","standby":true}`, 4 * time.Minute, true},
		{`{"phase":"holding","standby":true}`, 6 * time.Minute, false},
		{`{"phase":"yielded","stand`, 0, false},
	} {
		hc := testHandover(t, "pod", "")
		if c.record != "" {
			path, at := filepath.Join(hc.Dir, "handover.json"), time.Now().Add(-c.age)
			if err := errors.Join(os.WriteFile(path, []byte(c.record), 0o600), os.Chtimes(path, at, at)); err != nil {
				t.Fatal(err)
			}
		}
		if got := StandsBy(hc.Dir); got != c.want {
			t.Errorf("StandsBy with %q, %s old = %v, want %v", c.record, c.age, got, c.want)
		}
	}
}

// Only a yield while ready makes a Pod stand by, and only ready ends that.
func TestStandbyRecord(t *testing.T) {
	for _, c := range []struct {
		phases []string
		want   bool
	}{
		{[]string{phaseHolding, phaseYielded}, false},
		{[]string{phaseHolding, phaseReady, phaseYielded}, true},
		{[]string{phaseReady, phaseYielded, phaseHolding}, true},
		{[]string{phaseReady, phaseYielded, phaseHolding, phaseReady}, false},
	} {
		h := opened(t, testHandover(t, "pod", ""))
		for _, p := range c.phases {
			if err := h.set(p); err != nil {
				t.Fatal(err)
			}
		}
		if got := StandsBy(h.Dir); got != c.want {
			t.Errorf("after %q: StandsBy %v, want %v", c.phases, got, c.want)
		}
	}
}

// A Pod that took the lock back stands by after another yield only if it
// still did before it.
func TestStandbyAfterSecondYield(t *testing.T) {
	for _, c := range []struct {
		age  time.Duration
		want bool
	}{{time.Minute, true}, {time.Hour, false}} {
		hc := testHandover(t, "pod", "")
		path, at := filepath.Join(hc.Dir, "handover.json"), time.Now().Add(-c.age)
		if err := errors.Join(os.WriteFile(path, []byte(`{"phase":"holding","standby":true}`), 0o600), os.Chtimes(path, at, at)); err != nil {
			t.Fatal(err)
		}
		asker, holder := net.Pipe()
		go func() { _, _ = fmt.Fprintln(asker, "newer"); _, _ = io.Copy(io.Discard, asker) }()
		if _, ok := opened(t, hc).answer(holder); !ok {
			t.Error("no yield")
		}
		_ = holder.Close()
		if got := StandsBy(hc.Dir); got != c.want {
			t.Errorf("%s after the lock came back: StandsBy %v, want %v", c.age, got, c.want)
		}
	}
}

// A Pod that got the lock back and starts again gets no new 5 minutes.
func TestStandbyNotRenewed(t *testing.T) {
	hc := testHandover(t, "pod", "")
	path, at := filepath.Join(hc.Dir, "handover.json"), time.Now().Add(-time.Hour)
	if err := errors.Join(os.WriteFile(path, []byte(`{"phase":"holding","standby":true}`), 0o600), os.Chtimes(path, at, at)); err != nil {
		t.Fatal(err)
	}
	if _, err := opened(t, hc).lock(t.Context(), func() (*state.Lock, error) { return &state.Lock{}, nil }); err != nil {
		t.Fatal(err)
	}
	if StandsBy(hc.Dir) {
		t.Error("the Pod stands by again after another start")
	}
}

// Another error than a held lock ends the wait, as does ctx.
func TestHandoverLockEnds(t *testing.T) {
	h := opened(t, testHandover(t, "pod", handoverSocket(t)))
	if _, err := h.lock(t.Context(), func() (*state.Lock, error) { return nil, syscall.EACCES }); !errors.Is(err, syscall.EACCES) {
		t.Errorf("lock = %v, want EACCES", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, err := h.lock(ctx, func() (*state.Lock, error) { cancel(); return nil, syscall.EWOULDBLOCK })
	if !errors.Is(err, errStoppedWaiting) || h.rec.Phase != "" {
		t.Errorf("lock = %v with phase %q, want it stopped and no phase", err, h.rec.Phase)
	}
}

// A Pod that cannot record that it holds the lock releases it.
func TestHandoverLockUnrecorded(t *testing.T) {
	hc := testHandover(t, "pod", "")
	hc.Dir = filepath.Join(hc.Dir, "gone")
	path := filepath.Join(t.TempDir(), "lock")
	take := func() (*state.Lock, error) { return state.AcquireLock(testSocket(t), path) }
	if _, err := opened(t, hc).lock(t.Context(), take); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock = %v, want the record's error", err)
	}
	l, err := take()
	if err != nil {
		t.Fatalf("the lock is still held: %v", err)
	}
	_ = l.Close()
}

// Only a node that another yielded to gives up, and only before it is ready.
func TestHandoverWatch(t *testing.T) {
	for _, c := range []struct {
		name    string
		from    string // the phase
		asked   bool
		readyAt time.Duration // never if 0
		gaveUp  bool
		phase   string
	}{
		{"ready in time", phaseHolding, true, 4 * time.Minute, false, phaseReady},
		{"not ready in time", phaseHolding, true, 0, true, phaseHolding},
		{"nobody yielded", phaseHolding, false, time.Hour, false, phaseReady},
		{"yielded meanwhile", phaseYielded, false, time.Minute, false, phaseYielded},
	} {
		t.Run(c.name, func(t *testing.T) {
			hc := testHandover(t, "pod", "")
			synctest.Test(t, func(t *testing.T) {
				h := opened(t, hc)
				h.asked, h.since = c.asked, time.Now()
				if err := h.set(c.from); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				var gaveUp error
				h.watch(t.Context(), func() string {
					if c.readyAt > 0 && time.Since(start) >= c.readyAt {
						return ""
					}
					return "nothing published yet"
				}, func(err error) { gaveUp = err })
				if errors.Is(gaveUp, errNotReady) != c.gaveUp || h.rec.Phase != c.phase {
					t.Errorf("gave up: %v, phase %q; want %v, %q", gaveUp, h.rec.Phase, c.gaveUp, c.phase)
				}
				if d := time.Since(start); c.gaveUp && (d < 5*time.Minute || d > 6*time.Minute) {
					t.Errorf("gave up after %s, want 5 minutes", d)
				}
			})
		})
	}
}

// with sets the Handover of a Run that shares the records of api.
func with(h Handover, api *fakeAPI) func(*Config) {
	return func(c *Config) { c.Handover, c.Store = &h, api }
}

// ended waits for Run's end and returns its error.
func (r *testRun) ended(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		r.done <- nil
		return err
	case <-time.After(publishWait):
		t.Fatal("Run did not end")
		return nil
	}
}

// eventAt returns when Run, which ended, last recorded an event of kind.
func (r *testRun) eventAt(t *testing.T, kind string) time.Time {
	t.Helper()
	var at time.Time
	for l := range strings.Lines(r.log.String()) {
		var e events.Event
		_, j, _ := strings.Cut(l, " ")
		if json.Unmarshal([]byte(j), &e) == nil && e.Kind == kind {
			at = r.epoch.Add(time.Duration(e.Boottime))
		}
	}
	if at.IsZero() {
		t.Fatalf("no %s event", kind)
	}
	return at
}

// A new Pod takes the node over once it asked, the old one's next Run
// waits, and takes it back when the new one is gone.
func TestRunHandover(t *testing.T) {
	t.Parallel()
	tn, dir, socket := newTestNode(t), t.TempDir(), handoverSocket(t)
	tn.api.eo = testEO()
	oldPod, newPod := with(testHandover(t, "old", socket), &tn.api), with(testHandover(t, "new", socket), &tn.api)
	old := startRunIn(t, tn, dir, oldPod)
	old.waitReadyz(t, http.StatusOK, publishWait)

	next := startRunNow(t, newTestNode(t), dir, newPod)
	if err := old.ended(t); !errors.Is(err, ErrYielded) {
		t.Fatalf("the old Run = %v, want ErrYielded", err)
	}
	next.waitReadyz(t, http.StatusOK, publishWait)
	resp, err := http.Get(next.readyz)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get(publish.PodHeader); got != "new" {
		t.Errorf("/readyz names Pod %q, want new", got)
	}

	back := startRunNow(t, newTestNode(t), dir, oldPod)
	time.Sleep(handoverTimes.yielded + 10*handoverTimes.poll)
	if got := readyz(next.readyz); got != http.StatusOK || back.listens.Load() != 0 {
		t.Fatalf("with the old Pod back: /readyz %d, %d listens of the old Pod; want 200, 0", got, back.listens.Load())
	}
	if err := next.stop(); err != nil {
		t.Fatal(err)
	}
	if unlock, lock := old.eventAt(t, "unlock"), next.eventAt(t, "lock"); !unlock.Before(lock) {
		t.Errorf("new Pod's lock at %s, old Pod's unlock at %s", lock, unlock)
	}
	back.waitReadyz(t, http.StatusOK, publishWait)
}

// A release that takes the lock and then fails, or is never ready, gives
// the node back to the old Pod and does not get it again.
func TestRunHandoverToBadRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		bad  func(*Config)
		want string
	}{
		{"fails with the lock", func(c *Config) {
			c.Listen = func() (net.Listener, error) { return nil, errors.New("bad release") }
		}, "bad release"},
		{"never ready", func(c *Config) {
			c.Store = &fakeAPI{listErrs: 1 << 30}
			c.Handover.ready = 300 * time.Millisecond
		}, errNotReady.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tn, dir, socket := newTestNode(t), t.TempDir(), handoverSocket(t)
			tn.api.eo = testEO()
			badPod := testHandover(t, "new", socket)
			oldPod, newPod := with(testHandover(t, "old", socket), &tn.api), with(badPod, &tn.api)
			old := startRunIn(t, tn, dir, oldPod)
			old.waitReadyz(t, http.StatusOK, publishWait)

			bad := startRunNow(t, newTestNode(t), dir, newPod, c.bad)
			if err := old.ended(t); !errors.Is(err, ErrYielded) {
				t.Fatalf("the old Run = %v, want ErrYielded", err)
			}
			back := startRunNow(t, newTestNode(t), dir, oldPod)
			if err := bad.ended(t); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the bad Run = %v, want %q", err, c.want)
			}
			again := startRunNow(t, newTestNode(t), dir, newPod, c.bad)
			back.waitReadyz(t, http.StatusOK, publishWait)
			if StandsBy(badPod.Dir) {
				t.Error("the bad Pod, never ready, stands by")
			}
			time.Sleep(handoverTimes.failed + 10*handoverTimes.poll)
			if got := readyz(back.readyz); got != http.StatusOK || again.listens.Load() != 0 {
				t.Errorf("with the bad release back: /readyz %d, want 200", got)
			}
			if err := again.stop(); err != nil {
				t.Errorf("the waiting Run = %v, want nil", err)
			}
		})
	}
}

// dialed connects to socket, which Run opens beside its first round.
func dialed(t *testing.T, socket string) net.Conn {
	t.Helper()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(time.Millisecond) {
		c, err := net.Dial("unix", socket)
		if err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// A bad release that is never ready ends in time also if it did not get the
// answer to its request, or got it in an earlier container. It releases the
// lock last, as the old Pod does.
func TestRunHandoverLimit(t *testing.T) {
	for _, name := range []string{"answer lost", "asker restarted"} {
		t.Run(name, func(t *testing.T) {
			tn, dir, socket := newTestNode(t), t.TempDir(), handoverSocket(t)
			tn.api.eo = testEO()
			released := make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			setVar(t, &closeLock, func(l *state.Lock) error {
				if other, err := state.AcquireLock(testSocket(t), filepath.Join(dir, filepath.Base(state.LockPath))); err == nil {
					_ = other.Close()
					t.Error("the lock was released before")
				}
				<-released
				return l.Close()
			})
			oldHandover := testHandover(t, "old", socket)
			oldPod, newPod := with(oldHandover, &tn.api), with(testHandover(t, "new", socket), &tn.api)
			bad := func(c *Config) {
				c.Store = &fakeAPI{listErrs: 1 << 30}
				c.Handover.ready = 300 * time.Millisecond
			}
			old := startRunIn(t, tn, dir, oldPod)
			t.Cleanup(release) // before old's own, which waits for its end
			old.waitReadyz(t, http.StatusOK, publishWait)
			if name == "answer lost" {
				for range 2 { // each keeps the holder from the next request for handoverTimes.answer
					c := dialed(t, socket)
					defer func() { _ = c.Close() }()
				}
			}
			next := startRunNow(t, newTestNode(t), dir, newPod, bad)
			for deadline := time.Now().Add(publishWait); opened(t, oldHandover).rec.Phase != phaseYielded; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no yield")
				}
			}
			if name == "asker restarted" {
				if err := next.stop(); err != nil {
					t.Fatal(err)
				}
				next = startRunNow(t, newTestNode(t), dir, newPod, bad)
			}
			release()
			if err := old.ended(t); !errors.Is(err, ErrYielded) {
				t.Fatalf("the old Run = %v, want ErrYielded", err)
			}
			if err := next.ended(t); !errors.Is(err, errNotReady) {
				t.Errorf("the bad Run = %v, want errNotReady", err)
			}
		})
	}
}

// usedState returns a state directory whose state.db an earlier Run made.
func usedState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	first := startRunIn(t, newTestNode(t), dir)
	first.waitReadyz(t, http.StatusOK, publishWait)
	if err := first.stop(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The time runs from the lock: a check of state.db that hangs ends too. Only
// one that was cut off refuses nothing.
func TestRunHandoverOpenHangs(t *testing.T) {
	for verdict, refuses := range map[state.Verdict]bool{state.Incomplete: false, state.Unreadable: true} {
		t.Run(verdict.String(), func(t *testing.T) {
			dir := usedState(t)
			c := testHandover(t, "new", handoverSocket(t))
			c.ready = 300 * time.Millisecond
			if err := os.WriteFile(filepath.Join(c.Dir, "handover.json"), []byte(`{"phase":"","asked":true}`), 0o600); err != nil {
				t.Fatal(err)
			}
			setVar(t, &verifyDB, func(ctx context.Context, _, _ string, _ uint64) state.Report {
				<-ctx.Done()
				return state.Report{Verdict: verdict, Evidence: ctx.Err().Error()}
			})
			r := startRunNow(t, newTestNode(t), dir, func(cfg *Config) { cfg.Handover = &c })
			err := r.ended(t)
			if _, refused := errors.AsType[*state.RefusalError](err); refused != refuses || !errors.Is(err, errNotReady) {
				t.Errorf("Run = %v, want errNotReady, a refusal: %v", err, refuses)
			}
			if got := nodeEvents(t, r.kube, "StateRefused"); (len(got) > 0) != refuses {
				t.Errorf("StateRefused Events %q, want any: %v", got, refuses)
			}
		})
	}
}

// The check of state.db has no limit in a Pod that asked nobody.
func TestRunHandoverSlowCheck(t *testing.T) {
	dir := usedState(t)
	c := testHandover(t, "pod", handoverSocket(t))
	c.ready = 100 * time.Millisecond
	check := verifyDB
	setVar(t, &verifyDB, func(ctx context.Context, path, uuid string, unwritten uint64) state.Report {
		select {
		case <-ctx.Done():
		case <-time.After(5 * c.ready):
		}
		return check(ctx, path, uuid, unwritten)
	})
	startRunNow(t, newTestNode(t), dir, func(cfg *Config) { cfg.Handover = &c }).waitReadyz(t, http.StatusOK, publishWait)
}

// askAsNew asks on socket for Pod new until the holder answers. Run opens the
// socket beside its first round.
func askAsNew(socket string) string {
	asker := &handover{Handover: Handover{PodUID: "new", Socket: socket}}
	got := asker.ask()
	for deadline := time.Now().Add(publishWait); got == "" && time.Now().Before(deadline); got = asker.ask() {
		time.Sleep(time.Millisecond)
	}
	return got
}

// A yield releases the lock last too.
func TestRunYieldReleasesLockLast(t *testing.T) {
	h := testHandover(t, "old", handoverSocket(t))
	releasesLockLast(t, func(r *testRun) error {
		if got := askAsNew(h.Socket); got != "yield" {
			return fmt.Errorf("answer %q, want yield", got)
		}
		if err := r.ended(t); !errors.Is(err, ErrYielded) {
			return fmt.Errorf("Run = %v, want ErrYielded", err)
		}
		return nil
	}, func(cfg *Config) { cfg.Handover = &h })
}

// A Run that yields in its first round, whose request to the API server
// that cuts off, still says that it yielded.
func TestRunYieldsInFirstRound(t *testing.T) {
	tn, socket := newTestNode(t), handoverSocket(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if got := askAsNew(socket); got != "yield" {
			t.Errorf("answer %q, want yield", got)
		}
		time.Sleep(200 * time.Millisecond) // the yield cancels the round
	}
	if err := startRunIn(t, tn, t.TempDir(), with(testHandover(t, "old", socket), &tn.api)).ended(t); !errors.Is(err, ErrYielded) {
		t.Errorf("Run = %v, want ErrYielded", err)
	}
}

func TestEndedBy(t *testing.T) {
	failed := errors.New("failed")
	for _, c := range []struct {
		handed    *error
		err, want error
	}{
		{nil, nil, nil},
		{nil, context.Canceled, context.Canceled},
		{&ErrYielded, nil, ErrYielded},
		{&ErrYielded, fmt.Errorf("list: %w", context.Canceled), ErrYielded},
		{&ErrYielded, failed, failed},
	} {
		if got := endedBy(c.handed, c.err); !errors.Is(got, c.want) || c.want == nil && got != nil {
			t.Errorf("endedBy(%v, %v) = %v, want %v", c.handed, c.err, got, c.want)
		}
	}
}
