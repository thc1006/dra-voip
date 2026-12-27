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
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/state"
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
