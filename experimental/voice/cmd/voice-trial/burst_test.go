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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

func TestSchedule(t *testing.T) {
	c, err := parseFlags([]string{"-out=x"})
	if err != nil {
		t.Fatal(err)
	}
	a := schedule(c)
	other := c
	other.Worker, other.Gate = "http://127.0.0.1:10080", "wait"
	if !slices.Equal(a, schedule(other)) {
		t.Error("the worker or the gate changes the delays")
	}
	other.Seed++
	if slices.Equal(a, schedule(other)) {
		t.Error("the seed does not change the delays")
	}
	if lo, hi := slices.Min(a), slices.Max(a); len(a) != c.Rounds*c.Burst || lo < c.Min || hi > c.Max {
		t.Errorf("%d delays from %s to %s, want %d from %s to %s", len(a), lo, hi, c.Rounds*c.Burst, c.Min, c.Max)
	}
}

func TestBurst(t *testing.T) {
	for _, tc := range []struct {
		name, gate              string
		pressure, queue         int
		delay, budget, reserve  time.Duration
		outcome, reason, status string
	}{
		{"free slots", "wait", 0, 16, 0, time.Minute, 0, "success", "", "ok"},
		{"reject without a slot", "reject", 4, 16, 0, time.Minute, 0, "fallback", "worker-unavailable", "capacity-full"},
		{"wait without a slot", "wait", 4, 16, 0, 15 * time.Millisecond, 0, "fallback", "deadline", "admission-canceled"},
		{"wait until the reserve", "wait", 4, 16, 0, time.Minute, time.Minute - time.Millisecond, "fallback", "worker-unavailable", "time-short"},
		{"no room to wait", "wait", 4, 0, 0, time.Minute, 0, "fallback", "worker-unavailable", "capacity-full"},
		{"slow worker", "wait", 0, 16, time.Minute, 15 * time.Millisecond, 0, "fallback", "deadline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config{Rounds: 1, Burst: 16, Gate: tc.gate, Queue: tc.queue, Capacity: 4, Pressure: tc.pressure, Min: tc.delay, Max: tc.delay,
				Poll: time.Millisecond, Budget: tc.budget, Reserve: tc.reserve}
			rows, peak, err := burst(t.Context(), c, 1, schedule(c))
			if err != nil || peak > c.Capacity-c.Pressure {
				t.Fatalf("burst() ran %d calls at once, %v, want at most %d", peak, err, c.Capacity-c.Pressure)
			}
			for i, s := range rows {
				status := tc.status
				if tc.reason == "deadline" && s.Status == "not-dispatched" {
					status = s.Status // a busy host got to the deadline first
				}
				if s.Index != i+1 || s.Outcome != tc.outcome || s.Reason != tc.reason || s.Invoked != (status == "ok") || (status != "" && s.Status != status) {
					t.Errorf("session %d: %+v, want %s %s %s", i+1, s, tc.outcome, tc.reason, tc.status)
				}
				if s.Checked < s.Submit || s.Decision < s.Checked || (tc.outcome == "success" && s.Checked >= s.Deadline) || s.Skew+s.Deadline < int64(tc.budget) || (tc.reason == "deadline" && s.Decision < s.Deadline) {
					t.Errorf("session %d: times out of order: %+v", i+1, s)
				}
			}
		})
	}
}

// TestBurstInterval has one slot, which a call holds for 22 of the 50 ms that
// ten sessions take to come.
func TestBurstInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config{Burst: 10, Interval: 5 * time.Millisecond, Gate: "reject", Capacity: 1, Poll: time.Millisecond, Budget: 30 * time.Millisecond}
		rows, _, err := burst(t.Context(), c, 1, slices.Repeat([]time.Duration{22 * time.Millisecond}, c.Burst))
		if err != nil {
			t.Fatal(err)
		}
		for i, s := range rows {
			if s.Skew != 0 || s.Admitted != (i%5 == 0) {
				t.Errorf("session %d began %d ns late, admitted %v", i+1, s.Skew, s.Admitted)
			}
		}
	})
}

// TestLateSession begins a turn after it was due. The clock of the session is
// ahead where the turn loses the CPU on its way to the grant.
func TestLateSession(t *testing.T) {
	for _, tc := range []struct {
		late, lost time.Duration
		outcome    string
	}{
		{20 * time.Millisecond, 0, "success"},
		{30 * time.Millisecond, 0, "fallback"},
		{20 * time.Millisecond, 3 * time.Millisecond, "success"},
	} {
		synctest.Test(t, func(t *testing.T) {
			c := config{Capacity: 1, Poll: time.Millisecond, Budget: 30 * time.Millisecond}
			var a tally
			now := func() time.Time { return time.Now().Add(tc.lost) }
			session, err := voice.Open(voice.Config{Tenant: "trial", Record: a.note, Now: now})
			if err != nil {
				t.Fatal(err)
			}
			var s sample
			if err := dispatch(t.Context(), c, newPool(c), &s, session, &a, time.Now().Add(-tc.late)); err != nil {
				t.Fatal(err)
			}
			if a.outcome != tc.outcome || s.Skew != int64(tc.late) || s.Late != int64(tc.late+tc.lost) || s.Deadline != int64(c.Budget-tc.late+tc.lost) {
				t.Errorf("%s late and %s lost: %s, %+v", tc.late, tc.lost, a.outcome, s)
			}
		})
	}
}

// TestShortUntilDeadline holds up a call that the reserve refused until its
// own deadline has passed too.
func TestShortUntilDeadline(t *testing.T) {
	p := newPool(config{Gate: "wait", Queue: 1, Reserve: 400 * time.Millisecond})
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	w := worker{pool: p}
	done := make(chan error, 1)
	go func() {
		_, err := w.Ask(ctx, voice.Assignment{}, wire.Turn{})
		done <- err
	}()
	for waits := false; !waits && ctx.Err() == nil; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		if waits = len(p.waiting) == 1; waits {
			<-ctx.Done()
		}
		p.mu.Unlock()
	}
	if err := <-done; err == nil || w.seen.Status != "time-short" {
		t.Errorf("Ask() = %v, seen %+v, want time-short", err, w.seen)
	}
}

// TestCancelDuringCall ends the turn while the HTTP worker has it.
func TestCancelDuringCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn, err := wire.Decode(r.Body)
		if err != nil {
			t.Error(err)
		}
		cancel()
		<-release
		_ = json.NewEncoder(w).Encode(turn)
	}))
	defer srv.Close()
	defer close(release)
	w := worker{Trusted: voice.Trusted{URL: srv.URL}, pool: newPool(config{Capacity: 1})}
	_, err := w.Ask(ctx, voice.Assignment{}, wire.Turn{Session: "s", Epoch: 1, Turn: 1, Request: "r", Text: voice.Phrase})
	if err == nil || w.seen.Status != "call-canceled" || !w.seen.Invoked || len(w.pool.slots) != 0 {
		t.Errorf("Ask() = %v, seen %+v with %d slots taken, want call-canceled and none", err, w.seen, len(w.pool.slots))
	}
}

func TestTally(t *testing.T) {
	ok := observation{Status: "ok"}
	for _, tc := range []struct {
		name  string
		kinds []string
		seen  observation
		at    time.Duration // of the events, after the deadline
		ok    bool
	}{
		{"start", []string{"open", "shadow-start"}, ok, -1, true},
		{"fallback", []string{"deadline", "shadow-fallback"}, observation{}, 0, true},
		{"no decision", nil, ok, -1, false},
		{"two decisions", []string{"shadow-start", "shadow-start"}, ok, -1, false},
		{"fallback without a reason", []string{"shadow-fallback"}, ok, -1, false},
		{"start at the deadline", []string{"shadow-start"}, ok, 0, false},
		{"start without an answer", []string{"shadow-start"}, observation{}, -1, false},
	} {
		var a tally
		deadline := time.Now()
		for _, k := range tc.kinds {
			_ = a.note(voice.Event{Kind: k, At: deadline.Add(tc.at)})
		}
		if err := a.check(tc.seen, deadline); (err == nil) != tc.ok {
			t.Errorf("%s: check() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}
