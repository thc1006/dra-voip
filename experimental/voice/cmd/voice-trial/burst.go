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
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// observation is what the worker side saw of one turn.
type observation struct {
	Status   string `json:"worker_status"`
	Admitted bool   `json:"admitted"`
	Invoked  bool   `json:"invoked"`
	Wait     int64  `json:"admission_ns"`
	Service  int64  `json:"service_ns"`
	Call     int64  `json:"call_ns"`
}

// sample is one session of a round.
type sample struct {
	Round    int           `json:"round"`
	Index    int           `json:"index"`
	Delay    time.Duration `json:"target_delay_ns"`
	Skew     int64         `json:"release_to_begin_ns"`
	Late     int64         `json:"late_ns"`
	Submit   int64         `json:"submit_ns"`
	Checked  int64         `json:"checked_ns"`
	Decision int64         `json:"decision_ns"`
	Deadline int64         `json:"deadline_from_begin_ns"`
	Outcome  string        `json:"outcome"`
	Reason   string        `json:"fallback_reason,omitempty"`
	Error    string        `json:"error,omitempty"`
	observation
}

// worker holds a slot of the pool for delay before it asks the Trusted one.
type worker struct {
	voice.Trusted
	pool  *pool
	delay time.Duration
	seen  observation
}

func (w *worker) Ask(ctx context.Context, a voice.Assignment, t wire.Turn) (string, error) {
	start := time.Now()
	err := w.pool.acquire(ctx)
	w.seen.Wait = time.Since(start).Nanoseconds()
	if err != nil {
		w.seen.Status = "admission-canceled"
		switch {
		case errors.Is(err, errFull):
			w.seen.Status = "capacity-full"
		case errors.Is(err, errShort):
			w.seen.Status = "time-short"
		}
		return "", err
	}
	defer w.pool.release()
	w.seen.Admitted = true
	start = time.Now()
	defer func() { w.seen.Service = time.Since(start).Nanoseconds() }()
	w.seen.Status = "service-canceled"
	select {
	case <-ctx.Done():
	case <-time.After(w.delay):
	}
	if err := ended(ctx); err != nil {
		return "", err
	}
	w.seen.Invoked = true
	called := time.Now()
	text, err := w.Trusted.Ask(ctx, a, t)
	w.seen.Call = time.Since(called).Nanoseconds()
	switch {
	case err == nil:
		w.seen.Status = "ok"
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		w.seen.Status = "call-canceled"
	case ctx.Err() != nil:
		w.seen.Status = "call-error-at-cancel"
	default:
		w.seen.Status = "worker-error"
	}
	return text, err
}

// tally reads the decision of a session from its events.
type tally struct {
	decisions       int
	at              time.Time // when the grant was checked last
	outcome, reason string
}

func (a *tally) note(e voice.Event) error {
	switch e.Kind {
	case "shadow-start":
		a.decisions++
		a.at, a.outcome = e.At, "success"
	case "shadow-fallback":
		a.decisions++
		a.at, a.outcome = e.At, "fallback"
	case "deadline", "worker-unavailable", "rejected", "unassigned":
		a.reason = e.Kind
	}
	return nil
}

// check fails unless the session made one decision that fits what the worker
// saw, and a start before the deadline.
func (a *tally) check(seen observation, deadline time.Time) error {
	if a.decisions != 1 || (a.outcome == "fallback") != (a.reason != "") {
		return errors.New("not one shadow decision")
	}
	if a.outcome == "success" && seen.Status != "ok" {
		return errors.New("a start without an answer of the worker")
	}
	if a.outcome == "success" && !a.at.Before(deadline) {
		return errors.New("a start at or past the deadline")
	}
	return nil
}

// dispatch runs the turn of a session that was due to begin at due.
func dispatch(ctx context.Context, c config, p *pool, s *sample, session *voice.Session, a *tally, due time.Time) error {
	w := worker{Trusted: voice.Trusted{URL: c.Worker}, pool: p, delay: s.Delay, seen: observation{Status: "not-dispatched"}}
	start := time.Now()
	s.Skew = start.Sub(due).Nanoseconds()
	left := c.Budget - time.Duration(s.Skew)
	attempt, err := session.Begin(ctx, &w, left)
	s.Submit = time.Since(start).Nanoseconds()
	if err != nil {
		return err
	}
	end := attempt.Grant().Deadline()
	s.Deadline = end.Sub(start).Nanoseconds()
	s.Late = end.Add(-left).Sub(due).Nanoseconds() // when the grant was made
	tick := time.NewTicker(c.Poll)
	defer tick.Stop()
	deadline := time.NewTimer(time.Until(end))
	defer deadline.Stop()
	for done := false; !done; {
		done, err = attempt.Poll(session, func(bool) error { return errors.New("audio sent in shadow mode") })
		if done {
			break
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-deadline.C:
		}
	}
	s.Decision = time.Since(start).Nanoseconds()
	attempt.Wait() // the call may end after the decision
	s.observation = w.seen
	if err != nil {
		return err
	}
	s.Checked = a.at.Sub(start).Nanoseconds()
	return a.check(w.seen, end)
}

// schedule draws the delay of every session before the first one runs, so
// that no measurement changes them.
func schedule(c config) []time.Duration {
	rng := rand.New(rand.NewPCG(c.Seed, 1))
	d := make([]time.Duration, c.Rounds*c.Burst)
	for i := range d {
		d[i] = c.Min + time.Duration(rng.Int64N(int64(c.Max-c.Min)+1))
	}
	return d
}

// burst runs one session per delay and returns their samples and the most
// worker calls that ran together. Each session has a timer of its own, so none
// waits for another to begin.
func burst(ctx context.Context, c config, round int, delays []time.Duration) ([]sample, int, error) {
	p := newPool(c)
	rows := make([]sample, len(delays))
	var ready, done sync.WaitGroup
	gate := make(chan struct{})
	var opened time.Time
	ready.Add(len(rows))
	for i, d := range delays {
		s := &rows[i]
		*s = sample{Round: round, Index: i + 1, Delay: d}
		done.Go(func() {
			var a tally
			session, err := voice.Open(voice.Config{Tenant: "trial", Record: a.note})
			ready.Done()
			<-gate
			if err == nil {
				due := opened.Add(time.Duration(i) * c.Interval)
				if wait := time.Until(due); wait > 0 {
					select {
					case <-ctx.Done():
					case <-time.After(wait):
					}
				}
				err = errors.Join(dispatch(ctx, c, p, s, session, &a, due), session.Hangup())
			}
			s.Outcome, s.Reason = a.outcome, a.reason
			if err != nil {
				s.Outcome, s.Error = "error", err.Error()
			}
		})
	}
	ready.Wait()
	opened = time.Now()
	close(gate)
	done.Wait()
	peak := int(p.peak.Load())
	if len(p.slots) != 0 || peak > cap(p.slots) {
		return rows, peak, errors.New("the pool gave out more slots than it has, or lost one")
	}
	return rows, peak, ctx.Err()
}
