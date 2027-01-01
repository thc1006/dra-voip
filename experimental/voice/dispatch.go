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
	"sync"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// Backend finds a worker and asks it. It never gets the Session, and it must
// return soon after its ctx ends.
type Backend interface {
	Select(context.Context) (Assignment, error)
	Ask(context.Context, Assignment, wire.Turn) (string, error)
}

// Trusted is the worker at URL, or with no URL one in this process.
type Trusted struct{ URL string }

// Select returns the one worker there is.
func (t Trusted) Select(context.Context) (Assignment, error) {
	return Assignment{"trusted", "static", "local"}, nil
}

// Ask returns the text the worker suggests.
func (t Trusted) Ask(ctx context.Context, _ Assignment, in wire.Turn) (string, error) {
	if t.URL == "" {
		return in.Text, ctx.Err()
	}
	return wire.Ask(ctx, t.URL, in)
}

type result struct {
	owner Assignment
	text  string
	err   error
}

// Attempt asks one worker for the reply of one turn. The endpoint polls it,
// so that a late result meets no later turn.
type Attempt struct {
	g        *Grant
	worker   Backend
	ctx      context.Context // ends at the deadline too, unlike the grant's
	cancel   context.CancelFunc
	calls    sync.WaitGroup
	results  chan result
	selected bool
	done     bool
}

// Begin reserves the local fallback and starts to look for a worker, whose
// reply must come within budget.
func (s *Session) Begin(ctx context.Context, w Backend, budget time.Duration) (*Attempt, error) {
	life, stop := context.WithCancel(ctx)
	g, err := s.issue(life, Assignment{}, budget)
	if err != nil {
		stop()
		return nil, err
	}
	askCtx, cancel := context.WithDeadline(life, g.end)
	a := &Attempt{g: g, worker: w, ctx: askCtx, cancel: func() { stop(); cancel() }, results: make(chan result, 1)}
	a.calls.Go(func() {
		owner, err := w.Select(askCtx)
		a.results <- result{owner: owner, err: err}
	})
	return a, nil
}

// Stop revokes the attempt's grant. A reply that plays already goes on until
// Interrupt or Hangup.
func (a *Attempt) Stop() { a.cancel() }

// Wait returns once the worker calls of a stopped or finished attempt ended.
func (a *Attempt) Wait() { a.calls.Wait() }

// Grant is the attempt's latest grant.
func (a *Attempt) Grant() *Grant { return a.g }

// bind makes the grant for the worker that was found, if old still holds.
func (s *Session) bind(old *Grant, owner Assignment) (*Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(old); err != nil {
		return nil, err
	}
	return s.grant(old.ctx, owner, old.end, "assigned")
}

// Poll moves the attempt on without waiting and reports whether it ended.
// At the start of a reply it calls send, which tells the fallback by local.
func (a *Attempt) Poll(s *Session, send func(local bool) error) (done bool, err error) {
	if a.done {
		return true, errConsumed
	}
	defer func() {
		if done {
			a.done = true
			a.cancel()
		}
	}()
	if err := a.g.ctx.Err(); err != nil {
		return true, err
	}
	if a.ctx.Err() != nil || !s.cfg.Now().Before(a.g.end) {
		return true, a.fallback(s, "deadline", send)
	}
	select {
	case r := <-a.results:
		if !a.selected {
			return a.ask(s, r, send)
		}
		return true, a.start(s, r, send)
	default:
		return false, nil
	}
}

// ask sends the turn to the worker that Select found.
func (a *Attempt) ask(s *Session, r result, send func(bool) error) (done bool, err error) {
	if r.err != nil || !r.owner.Valid() {
		return true, a.fallback(s, "unassigned", send)
	}
	g, err := s.bind(a.g, r.owner)
	if errors.Is(err, errExpired) {
		return true, a.fallback(s, "deadline", send)
	}
	if err != nil {
		return true, err
	}
	a.g, a.selected = g, true
	a.calls.Go(func() {
		text, err := a.worker.Ask(a.ctx, r.owner, g.Input())
		a.results <- result{r.owner, text, err}
	})
	return false, nil
}

// start plays what the worker answered.
func (a *Attempt) start(s *Session, r result, send func(bool) error) error {
	if r.err != nil {
		return a.fallback(s, "worker-unavailable", send)
	}
	err := s.Enqueue(a.g, r.owner, r.text)
	if errors.Is(err, errExpired) {
		return a.fallback(s, "deadline", send)
	}
	if err != nil {
		return a.fallback(s, "rejected", send)
	}
	sent := false // from then on the turn has no other reply
	err = s.Start(a.g, r.owner, func() error { sent = true; return send(false) })
	if !sent && errors.Is(err, errExpired) {
		return a.fallback(s, "deadline", send)
	}
	return err
}

func (a *Attempt) fallback(s *Session, reason string, send func(bool) error) error {
	if err := s.reason(a.g, reason); err != nil {
		return err
	}
	sent := false
	err := s.Fallback(a.g, func() error { sent = true; return send(true) })
	if !sent && errors.Is(err, errExpired) {
		return nil // past the grace too, so the turn has no reply
	}
	return err
}

// reason logs why g ends in the fallback.
func (s *Session) reason(g *Grant, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(g); err != nil && !errors.Is(err, errExpired) {
		return err
	}
	return s.note(kind, g)
}
