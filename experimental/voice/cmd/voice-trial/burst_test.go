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
	other.Worker = "http://127.0.0.1:10080"
	if !slices.Equal(a, schedule(other)) {
		t.Error("the worker changes the delays")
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
		name                    string
		delay, budget           time.Duration
		outcome, reason, status string
	}{
		{"in time", 0, time.Minute, "success", "", "ok"},
		{"slow worker", time.Minute, 15 * time.Millisecond, "fallback", "deadline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config{Rounds: 1, Burst: 16, Min: tc.delay, Max: tc.delay, Poll: time.Millisecond, Budget: tc.budget}
			rows, err := burst(t.Context(), c, 1, schedule(c))
			if err != nil {
				t.Fatal(err)
			}
			for i, s := range rows {
				if s.Index != i+1 || s.Outcome != tc.outcome || s.Reason != tc.reason || s.Invoked != (tc.status == "ok") || (tc.status != "" && s.Status != tc.status) {
					t.Errorf("session %d: %+v, want %s %s %s", i+1, s, tc.outcome, tc.reason, tc.status)
				}
				if s.Checked < s.Submit || s.Decision < s.Checked || (tc.outcome == "success" && s.Checked >= s.Deadline) || s.Deadline < int64(tc.budget) || (tc.reason == "deadline" && s.Decision < s.Deadline) {
					t.Errorf("session %d: times out of order: %+v", i+1, s)
				}
			}
		})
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
	w := worker{Trusted: voice.Trusted{URL: srv.URL}}
	_, err := w.Ask(ctx, voice.Assignment{}, wire.Turn{Session: "s", Epoch: 1, Turn: 1, Request: "r", Text: voice.Phrase})
	if err == nil || w.seen.Status != "call-canceled" || !w.seen.Invoked {
		t.Errorf("Ask() = %v, seen %+v, want call-canceled", err, w.seen)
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
