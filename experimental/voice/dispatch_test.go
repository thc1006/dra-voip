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

package voice

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// worker answers as owner once release is closed, or with err.
type worker struct {
	owner   Assignment
	release chan struct{}
	err     error
}

func (w worker) Select(context.Context) (Assignment, error) { return w.owner, nil }

func (w worker) Ask(_ context.Context, _ Assignment, t wire.Turn) (string, error) {
	if w.release != nil {
		<-w.release
	}
	return t.Text, w.err
}

// poll polls a until it ends and returns "worker", "fallback" or "" for what
// was played.
func poll(t *testing.T, s *Session, a *Attempt) (string, error) {
	t.Helper()
	var played string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); runtime.Gosched() {
		done, err := a.Poll(s, func(local bool) error {
			if played != "" {
				t.Errorf("second reply after the one of the %s", played)
			}
			played = "worker"
			if local {
				played = "fallback"
			}
			return nil
		})
		if done {
			return played, err
		}
	}
	t.Fatal("the attempt did not end")
	return "", nil
}

func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    Backend
		want string
	}{
		{"in process", Trusted{}, "worker"},
		{"worker", worker{owner: one}, "worker"},
		{"no worker", worker{}, "fallback"},
		{"failed worker", worker{owner: one, err: errors.New("gone")}, "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, Config{Live: true})
			a, err := s.Begin(t.Context(), tc.w, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := poll(t, s, a); err != nil || got != tc.want {
				t.Errorf("reply of the %q, %v, want the %s", got, err, tc.want)
			}
			a.Wait()
			if done, err := a.Poll(s, nil); !done || !errors.Is(err, errConsumed) {
				t.Errorf("Poll after the end = %v, %v, want %v", done, err, errConsumed)
			}
		})
	}
}

// TestLateAnswer has the endpoint move on while the worker thinks.
func TestLateAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(context.Context, *Session, *Attempt) error
		want string
		err  error
	}{
		{"new grant", func(ctx context.Context, s *Session, _ *Attempt) error {
			_, err := s.issue(ctx, two, time.Minute)
			return err
		}, "", errStale},
		{"interrupt", func(_ context.Context, s *Session, _ *Attempt) error { return s.Interrupt() }, "", errStale},
		{"hangup", func(_ context.Context, s *Session, _ *Attempt) error { return s.Hangup() }, "", errClosed},
		{"stop", func(_ context.Context, _ *Session, a *Attempt) error { a.Stop(); return nil }, "", context.Canceled},
		{"deadline", func(context.Context, *Session, *Attempt) error { return nil }, "fallback", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			s := open(t, Config{Live: true, Now: func() time.Time { return now }})
			release := make(chan struct{})
			a, err := s.Begin(t.Context(), worker{owner: one, release: release}, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			for !a.selected {
				if done, err := a.Poll(s, nil); done {
					t.Fatalf("Poll() ended with %v before the worker answered", err)
				}
				runtime.Gosched()
			}
			if err := tc.do(t.Context(), s, a); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Hour)
			close(release)
			a.Wait()
			if got, err := poll(t, s, a); got != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("reply of the %q, %v, want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

// TestLateWorker has the caller interrupt before a worker was found.
func TestLateWorker(t *testing.T) {
	s := open(t, Config{Live: true})
	a, err := s.Begin(t.Context(), worker{owner: one}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if got, err := poll(t, s, a); got != "" || !errors.Is(err, errStale) {
		t.Errorf("reply of the %q, %v, want none and %v", got, err, errStale)
	}
}

// TestDeadlineInPoll has the deadline pass during a Poll that has the answer
// of the worker: after its own look at the clock, or while it logs an event.
func TestDeadlineInPoll(t *testing.T) {
	for _, when := range []string{"receive", "queue", "intent-start"} {
		t.Run(when, func(t *testing.T) {
			now, looks := time.Now(), -1
			var kinds []string
			s := open(t, Config{Live: true, Now: func() time.Time {
				if looks >= 0 {
					looks++
				}
				if looks == 2 {
					now = now.Add(time.Hour)
				}
				return now
			}, Record: func(e Event) error {
				kinds = append(kinds, e.Kind)
				if e.Kind == when {
					now = now.Add(time.Hour)
				}
				return nil
			}})
			a, err := s.Begin(t.Context(), worker{owner: one}, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			for !a.selected {
				if done, err := a.Poll(s, nil); done {
					t.Fatalf("Poll() ended with %v before the worker answered", err)
				}
				runtime.Gosched()
			}
			a.Wait()
			if when == "receive" {
				looks = 0
			}
			got, err := poll(t, s, a)
			if got != "fallback" || err != nil || !slices.Contains(kinds, "deadline") || slices.Contains(kinds, "rejected") {
				t.Errorf("reply of the %q, %v after %q, want the fallback for the deadline", got, err, kinds)
			}
		})
	}
}

// TestSendExpired has the send of a reply fail with the error that a late
// grant gives.
func TestSendExpired(t *testing.T) {
	for name, w := range map[string]worker{"worker": {owner: one}, "fallback": {}} {
		t.Run(name, func(t *testing.T) {
			s := open(t, Config{Live: true})
			a, err := s.Begin(t.Context(), w, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			sent := 0
			for done := false; !done; runtime.Gosched() {
				done, err = a.Poll(s, func(bool) error { sent++; return errExpired })
			}
			if sent != 1 || !errors.Is(err, errExpired) || errors.Is(err, errConsumed) {
				t.Errorf("%d sends and %v, want one and %v alone", sent, err, errExpired)
			}
		})
	}
}

func TestEndBeforeReply(t *testing.T) {
	// Stop comes while the log of the intent is written.
	for _, tc := range []struct {
		kind string
		w    Backend
	}{{"intent-start", Trusted{}}, {"intent-fallback", worker{}}} {
		t.Run(tc.kind, func(t *testing.T) {
			var a *Attempt
			s := open(t, Config{Live: true, Record: func(e Event) error {
				if e.Kind == tc.kind {
					a.Stop()
				}
				return nil
			}})
			a, err := s.Begin(t.Context(), tc.w, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := poll(t, s, a); got != "" || !errors.Is(err, context.Canceled) {
				t.Errorf("reply of the %q, %v, want none and %v", got, err, context.Canceled)
			}
		})
	}
	t.Run("deadline of the call", func(t *testing.T) {
		s := open(t, Config{Live: true})
		ctx, cancel := context.WithDeadline(t.Context(), time.Now())
		defer cancel()
		a, err := s.Begin(ctx, Trusted{}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := poll(t, s, a); got != "" || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("reply of the %q, %v, want none and %v", got, err, context.DeadlineExceeded)
		}
	})
}

// TestNoReplyAfterGrace has the endpoint poll too late for the fallback too.
func TestNoReplyAfterGrace(t *testing.T) {
	now := time.Now()
	s := open(t, Config{Live: true, Grace: 1, Now: func() time.Time { return now }})
	a, err := s.Begin(t.Context(), worker{}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute + 1)
	if got, err := poll(t, s, a); got != "" || err != nil {
		t.Errorf("reply of the %q, %v, want none", got, err)
	}
	if err := s.Interrupt(); err != nil {
		t.Errorf("the call ended: %v", err)
	}
}
