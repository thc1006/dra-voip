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
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	one = Assignment{"stable", "A", "pool"}
	two = Assignment{"stable", "B", "pool"}
)

func open(t *testing.T, c Config) *Session {
	t.Helper()
	c.Tenant = "t"
	s, err := Open(c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func issue(t *testing.T, s *Session, owner Assignment) *Grant {
	t.Helper()
	g, err := s.issue(t.Context(), owner, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func enqueue(t *testing.T, s *Session, g *Grant, owner Assignment) {
	t.Helper()
	if err := s.Enqueue(g, owner, Phrase); err != nil {
		t.Fatal(err)
	}
}

// counter is a sink that counts its packets and fails with err.
type counter struct {
	n   atomic.Int32
	err error
}

func (c *counter) send() error {
	c.n.Add(1)
	return c.err
}

func (c *counter) want(t *testing.T, n int32) {
	t.Helper()
	if got := c.n.Load(); got != n {
		t.Errorf("%d packets sent, want %d", got, n)
	}
}

func wantErr(t *testing.T, call string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s = %v, want %v", call, got, want)
	}
}

// TestEventTime wants the monotonic reading kept, as the wall clock may be
// set during a call.
func TestEventTime(t *testing.T) {
	var at time.Time
	open(t, Config{Record: func(e Event) error { at = e.At; return nil }})
	if at.String() == at.Round(0).String() {
		t.Errorf("event at %v has no monotonic reading", at)
	}
}

func TestStartOnce(t *testing.T) {
	s := open(t, Config{Live: true})
	g := issue(t, s, one)
	var out counter
	wantErr(t, "Start before Enqueue", s.Start(g, one, out.send), errNotQueued)
	if err := s.Enqueue(g, one, "another text"); err == nil {
		t.Error("Enqueue took another text")
	}
	enqueue(t, s, g, one)
	enqueue(t, s, g, one)
	out.want(t, 0)
	if err := s.Start(g, one, out.send); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "second Start", s.Start(g, one, out.send), errConsumed)
	_, err := s.issue(t.Context(), two, time.Minute)
	wantErr(t, "issue after Start", err, errConsumed)
	out.want(t, 1)
}

func TestOtherWorkerIsFinal(t *testing.T) {
	s := open(t, Config{Live: true})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	var out counter
	wantErr(t, "Start from another worker", s.Start(g, two, out.send), errAssignment)
	wantErr(t, "Enqueue after it", s.Enqueue(g, one, Phrase), errAssignment)
	wantErr(t, "Start after it", s.Start(g, one, out.send), errAssignment)
	out.want(t, 0)
}

func TestOtherSession(t *testing.T) {
	var kinds []Event
	s, other := open(t, Config{Live: true}), open(t, Config{Live: true, Record: func(e Event) error { kinds = append(kinds, e); return nil }})
	g := issue(t, s, one)
	if g.Input().Session == issue(t, other, one).Input().Session {
		t.Error("two calls share a session ID")
	}
	wantErr(t, "Enqueue with the grant of another call", other.Enqueue(g, one, Phrase), errStale)
	if slices.ContainsFunc(kinds, func(e Event) bool { return e.Request == g.id || e.Action.Session == g.action.Session }) {
		t.Errorf("events of a call name another one: %+v", kinds)
	}
}

// TestDeadlinePassesInLog has the log of the intent outlast the grant.
func TestDeadlinePassesInLog(t *testing.T) {
	now := time.Unix(1, 0)
	s := open(t, Config{Live: true, Now: func() time.Time { return now }, Record: func(e Event) error {
		if e.Kind == "intent-start" {
			now = now.Add(time.Minute)
		}
		return nil
	}})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	var out counter
	wantErr(t, "Start", s.Start(g, one, out.send), errExpired)
	out.want(t, 0)
}

func TestGrace(t *testing.T) {
	if _, err := Open(Config{Tenant: "t", Grace: -1}); err == nil {
		t.Error("Open took a negative grace")
	}
	for _, tc := range []struct {
		name              string
		grace, late, slow time.Duration // slow is the log of the intent
		err               error
		sent              int32
	}{
		{"at the deadline", 10, 0, 0, nil, 1},
		{"just in time", 10, 9, 0, nil, 1},
		{"too late", 10, 10, 0, errExpired, 0},
		{"too late after the log", 10, 0, 10, errExpired, 0},
		{"no limit", 0, time.Hour, 0, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1, 0)
			s := open(t, Config{Live: true, Grace: tc.grace, Now: func() time.Time { return now }, Record: func(e Event) error {
				if e.Kind == "intent-fallback" {
					now = now.Add(tc.slow)
				}
				return nil
			}})
			g := issue(t, s, one)
			now = g.end.Add(tc.late)
			var out counter
			wantErr(t, "Fallback", s.Fallback(g, out.send), tc.err)
			out.want(t, tc.sent)
		})
	}
}

func TestShadow(t *testing.T) {
	var last string
	s := open(t, Config{Record: func(e Event) error { last = e.Kind; return nil }})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	var out counter
	if err := s.Start(g, one, out.send); err != nil || last != "shadow-start" {
		t.Errorf("Start() = %v after event %s, want shadow-start", err, last)
	}
	out.want(t, 0)
	wantErr(t, "second Start", s.Start(g, one, out.send), errConsumed)
}

func TestLogFailure(t *testing.T) {
	full := errors.New("disk full")
	s := open(t, Config{Live: true, Record: func(e Event) error {
		if e.Kind == "intent-start" {
			return full
		}
		return nil
	}})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	var out counter
	wantErr(t, "Start", s.Start(g, one, out.send), full)
	_, err := s.issue(t.Context(), one, time.Minute)
	wantErr(t, "issue after it", err, errClosed)
	out.want(t, 0)
}

func TestFallback(t *testing.T) {
	now := time.Unix(1, 0)
	s := open(t, Config{Live: true, Now: func() time.Time { return now }})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	now = now.Add(time.Minute)
	var out counter
	wantErr(t, "Start at the deadline", s.Start(g, one, out.send), errExpired)
	if err := s.Fallback(g, out.send); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "second Fallback", s.Fallback(g, out.send), errConsumed)
	out.want(t, 1)
}

func TestUncertainStart(t *testing.T) {
	s := open(t, Config{Live: true})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	out := counter{err: errors.New("no buffer")}
	wantErr(t, "Start", s.Start(g, one, out.send), out.err)
	wantErr(t, "Fallback after it", s.Fallback(g, out.send), errConsumed)
	wantErr(t, "Frame after it", s.Frame(g, out.send), errStale)
	out.want(t, 1)
}

func TestInterrupt(t *testing.T) {
	s := open(t, Config{Live: true})
	a := issue(t, s, one)
	var out counter
	if err := s.Fallback(a, out.send); err != nil {
		t.Fatal(err)
	}
	if err := s.Frame(a, out.send); err != nil {
		t.Fatal(err)
	}
	if err := s.Interrupt(); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "Frame of the last turn", s.Frame(a, out.send), errStale)
	b := issue(t, s, two)
	wantErr(t, "Fallback of the last turn", s.Fallback(a, out.send), errStale)
	enqueue(t, s, b, two)
	out.want(t, 2)
	if err := s.Start(b, two, out.send); err != nil || b.Input().Turn != 2 {
		t.Errorf("Start() of turn %d = %v, want turn 2 to start", b.Input().Turn, err)
	}
	wantErr(t, "Frame of the last turn while the next plays", s.Frame(a, out.send), errStale)
	out.want(t, 3)
}

// TestOneReplyOfMany has callers race for one reply, then the call ends.
func TestOneReplyOfMany(t *testing.T) {
	s := open(t, Config{Live: true})
	g := issue(t, s, one)
	enqueue(t, s, g, one)
	var out counter
	var wg sync.WaitGroup
	for i := range 128 {
		wg.Go(func() {
			if i%2 == 0 {
				_ = s.Fallback(g, out.send)
			} else {
				_ = s.Start(g, one, out.send)
			}
		})
	}
	wg.Wait()
	if err := s.Hangup(); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "Frame after Hangup", s.Frame(g, out.send), errClosed)
	wantErr(t, "Fallback after Hangup", s.Fallback(g, out.send), errClosed)
	out.want(t, 1)
}

// TestOrders tries every order of eight events: workers A and then B are
// asked, each queues and starts its reply, A twice, and the caller
// interrupts. The reply must start at the first event that allows it.
func TestOrders(t *testing.T) {
	const (
		queueA = iota
		startA
		queueA2
		startA2
		issueB
		queueB
		startB
		interrupt
		events
	)
	after := [events]uint{startA: 1 << queueA, startA2: 1 << queueA2, queueB: 1 << issueB, startB: 1 << queueB, interrupt: 1 << issueB}
	first := func(order []int) int {
		at := func(e int) int { return slices.Index(order, e) }
		for i, e := range order {
			if ((e == startA || e == startA2) && i < at(issueB)) || (e == startB && i < at(interrupt)) {
				return i
			}
		}
		return -1
	}
	play := func(order []int) int {
		s := open(t, Config{Live: true})
		a := issue(t, s, one)
		var b *Grant
		started := -1
		for i, e := range order {
			send := func() error {
				if started >= 0 {
					t.Errorf("order %v: replies at %d and %d", order, started, i)
				}
				started = i
				return nil
			}
			switch e {
			case queueA, queueA2:
				_ = s.Enqueue(a, one, Phrase)
			case startA, startA2:
				_ = s.Start(a, one, send)
			case issueB:
				b, _ = s.issue(t.Context(), two, time.Minute) // refused once A replied
			case queueB:
				_ = s.Enqueue(b, two, Phrase)
			case startB:
				_ = s.Start(b, two, send)
			case interrupt:
				if err := s.Interrupt(); err != nil {
					t.Fatal(err)
				}
			}
		}
		return started
	}
	orders := 0
	var visit func([]int, uint)
	visit = func(order []int, done uint) {
		if len(order) == events {
			orders++
			if got, want := play(order), first(order); got != want {
				t.Fatalf("order %v: reply at %d, want %d", order, got, want)
			}
			return
		}
		for e, m := range after {
			if done&(1<<e) == 0 && done&m == m {
				visit(append(order, e), done|1<<e)
			}
		}
	}
	visit(nil, 0)
	if orders != 1260 {
		t.Errorf("%d orders tried, want 1260", orders)
	}
}
