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

// Package voice decides whether the one endpoint of a synthetic call may
// start a reply. It is an experiment: it touches no relay and no DRA
// claim, and it keeps nothing over a restart.
package voice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// Phrase is the only text a worker may have played.
const Phrase = "hello"

var (
	errClosed     = errors.New("session closed")
	errStale      = errors.New("grant revoked")
	errExpired    = errors.New("grant expired")
	errConsumed   = errors.New("reply of this turn already used")
	errNotQueued  = errors.New("reply not queued")
	errAssignment = errors.New("no worker assigned, or another one")
)

// Action names the one reply of a turn. It stays the same over every worker
// that is asked for it.
type Action struct {
	Tenant, Session string
	Turn            uint64
	Slot            string
}

// Assignment is the worker a turn went to.
type Assignment struct{ Actor, Activation, Worker string }

// Valid reports whether a names a worker.
func (a Assignment) Valid() bool { return a.Actor != "" && a.Activation != "" && a.Worker != "" }

// Event is one line of the endpoint's log. A start or fallback has the time
// at which its grant was checked last, before the first packet.
type Event struct {
	At        time.Time
	ElapsedNS int64
	Kind      string
	Action    Action
	Grant     uint64
	Request   string
	Owner     Assignment
}

// Config holds what Open needs.
type Config struct {
	Tenant string
	Live   bool              // without it a reply is logged and never sent
	Record func(Event) error // runs under the session's lock
	Now    func() time.Time  // time.Now if nil
	Grace  time.Duration     // for a fallback to start after the deadline, or 0 for any time
}

// Session is one answered call. Its callbacks must return soon and must not
// call it.
type Session struct {
	mu         sync.Mutex
	cfg        Config
	started    time.Time
	action     Action
	generation uint64
	current    *Grant
	fault      error // of Record, which closes the session

	closed, consumed, queued, playing bool

	noWorker bool // current may only start the local fallback
}

// Grant allows one reply until its deadline, while it is the latest one.
type Grant struct {
	ctx    context.Context // the attempt's; its end revokes the grant
	action Action
	epoch  uint64
	id     string
	owner  Assignment
	end    time.Time
}

// Input is the turn to send to the worker.
func (g *Grant) Input() wire.Turn {
	return wire.Turn{Session: g.action.Session, Turn: g.action.Turn, Epoch: g.epoch, Request: g.id, Text: Phrase}
}

// Deadline is when a worker's reply comes too late.
func (g *Grant) Deadline() time.Time { return g.end }

// Owner is the worker the grant is for.
func (g *Grant) Owner() Assignment { return g.owner }

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

// Open starts the session of a newly answered call, with an ID of its own
// also when the same number is called again.
func Open(c Config) (*Session, error) {
	if c.Tenant == "" {
		return nil, errors.New("empty tenant")
	}
	if c.Grace < 0 {
		return nil, errors.New("negative grace")
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	s := &Session{cfg: c, started: c.Now(), action: Action{Tenant: c.Tenant, Session: newID(), Turn: 1, Slot: "reply"}}
	if err := s.note("open", nil); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) note(kind string, g *Grant) error { return s.noteAt(s.cfg.Now(), kind, g) }

// noteAt logs an event of g. A log that fails closes the session.
func (s *Session) noteAt(now time.Time, kind string, g *Grant) error {
	if s.fault != nil {
		return s.fault
	}
	if s.cfg.Record == nil {
		return nil
	}
	e := Event{At: now, ElapsedNS: now.Sub(s.started).Nanoseconds(), Kind: kind, Action: s.action}
	if g != nil {
		e.Action, e.Grant, e.Request, e.Owner = g.action, g.epoch, g.id, g.owner
	}
	if err := s.cfg.Record(e); err != nil {
		s.fault = fmt.Errorf("event log: %w", err)
		s.closed = true
		s.clear()
	}
	return s.fault
}

func (s *Session) clear() { s.current, s.queued, s.playing = nil, false, false }

func (s *Session) check(g *Grant) error { return s.checkAt(s.cfg.Now(), g) }

func (s *Session) checkAt(now time.Time, g *Grant) error {
	switch {
	case s.closed:
		return errors.Join(errClosed, s.fault)
	case g == nil || s.current != g:
		return errStale
	case g.ctx.Err() != nil:
		return g.ctx.Err()
	case s.consumed:
		return errConsumed
	case !now.Before(g.end):
		return errExpired
	}
	return nil
}

// checkOwner fails for good once another worker was seen for the grant.
func (s *Session) checkOwner(g *Grant, from Assignment) error {
	if s.noWorker || !from.Valid() || from != g.owner {
		s.noWorker, s.queued = true, false
		return errAssignment
	}
	return nil
}

func (s *Session) reject(g *Grant, err error) error {
	if g != nil && g.action.Session != s.action.Session {
		g = nil // the log of this session names no other
	}
	return errors.Join(err, s.note("reject: "+err.Error(), g))
}

// issue revokes the current grant and makes the next. Without an owner it
// only reserves the local fallback. The end of ctx revokes it.
func (s *Session) issue(ctx context.Context, owner Assignment, ttl time.Duration) (*Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.Join(errClosed, s.fault)
	}
	old := s.current
	s.clear()
	if old != nil {
		if err := s.note("revoke", old); err != nil {
			return nil, err
		}
	}
	if s.consumed {
		return nil, errConsumed
	}
	return s.grant(ctx, owner, s.cfg.Now().Add(ttl), "issue")
}

func (s *Session) grant(ctx context.Context, owner Assignment, end time.Time, kind string) (*Grant, error) {
	s.generation++
	g := &Grant{ctx: ctx, action: s.action, epoch: s.generation, id: newID(), owner: owner, end: end}
	s.current, s.noWorker = g, !owner.Valid()
	if err := s.note(kind, g); err != nil {
		return nil, err
	}
	return g, nil
}

// Enqueue takes the text that the worker from suggests.
func (s *Session) Enqueue(g *Grant, from Assignment, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(g); err != nil {
		return s.reject(g, err)
	}
	if err := s.checkOwner(g, from); err != nil {
		return s.reject(g, err)
	}
	if text != Phrase {
		return s.reject(g, errors.New("text not allowed"))
	}
	if s.queued {
		return s.note("coalesced", g)
	}
	s.queued = true
	return s.note("queue", g)
}

// Start plays the queued reply: send writes its first packet. The turn has
// no other reply after it, also if send fails.
func (s *Session) Start(g *Grant, from Assignment, send func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(g); err != nil {
		return s.reject(g, err)
	}
	if err := s.checkOwner(g, from); err != nil {
		return s.reject(g, err)
	}
	if !s.queued {
		return s.reject(g, errNotQueued)
	}
	return s.commit(g, "start", send)
}

// Fallback plays the local reply in place of the worker's, also past the
// deadline by less than the session's Grace.
func (s *Session) Fallback(g *Grant, send func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(g); err != nil && !errors.Is(err, errExpired) {
		return s.reject(g, err)
	}
	s.queued = false
	if err := s.note("revoke-for-fallback", g); err != nil {
		return err
	}
	return s.commit(g, "fallback", send)
}

func (s *Session) commit(g *Grant, kind string, send func() error) error {
	if err := s.note("intent-"+kind, g); err != nil {
		return err
	}
	// The log may have been slow, so the grant is checked once more.
	now := s.cfg.Now()
	err := s.checkAt(now, g)
	if kind == "fallback" && errors.Is(err, errExpired) && (s.cfg.Grace == 0 || now.Before(g.end.Add(s.cfg.Grace))) {
		err = nil
	}
	if err != nil {
		return s.reject(g, err)
	}
	s.consumed, s.queued = true, false
	if !s.cfg.Live {
		return s.noteAt(now, "shadow-"+kind, g)
	}
	if err := send(); err != nil {
		return errors.Join(err, s.note("uncertain-"+kind, g))
	}
	s.playing = true
	return s.noteAt(now, kind, g)
}

// Frame sends a further packet of the reply that g started.
func (s *Session) Frame(g *Grant, send func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	if !s.playing || s.current != g {
		return errStale
	}
	if err := send(); err != nil {
		s.playing = false
		return errors.Join(err, s.note("uncertain-frame", g))
	}
	return nil
}

// Heard logs what became of the caller's command: accepted, rejected or failed.
func (s *Session) Heard(result string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	return s.note("speech-"+result, nil)
}

// Interrupt ends the turn and its reply and begins the next turn.
func (s *Session) Interrupt() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errClosed
	}
	old := s.current
	s.clear()
	if err := s.note("interrupt", old); err != nil {
		return err
	}
	s.action.Turn++
	s.consumed = false
	return nil
}

// Hangup ends the session.
func (s *Session) Hangup() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return s.fault
	}
	s.closed = true
	old := s.current
	s.clear()
	return s.note("hangup", old)
}
