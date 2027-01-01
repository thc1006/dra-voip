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
