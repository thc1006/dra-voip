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

package relay

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
)

// ngCommands are Kamailio's commands the gate sends on; it answers ping itself.
var ngCommands = []string{"answer", "delete", "offer", "query"}

// ngKeys are the keys the gate sends on: Kamailio 6.1.6's for the v0.1 profile.
var ngKeys = []string{"call-id", "command", "from-tag", "received-from", "replace", "sdp", "sip-message-type", "supports", "to-tag"}

// ngFlags are the flags the gate sends on: those g2.cfg sets.
var ngFlags = []string{"port-latching", "recrypt", "strict-source"}

// offerFlags are the flags it sends on in an offer only: g2.cfg's track-state.
var offerFlags = []string{"track-state"}

// viaBranch is the via-branch of g2.cfg's forked calls: a branch of Kamailio's tm.
var viaBranch = regexp.MustCompile(`^z9hG4bK[0-9a-f]{1,4}\.[0-9a-f]{32}\.[0-9a-f]{1,2}$`)

// sdesOptions are the SDES options the gate sends on: RTPengine's suites but
// NULL ones, each offered alone, and its NULL suites left out.
var sdesOptions = []string{"only-AEAD_AES_256_GCM", "only-AEAD_AES_128_GCM", "only-AES_256_CM_HMAC_SHA1_80",
	"only-AES_256_CM_HMAC_SHA1_32", "only-AES_192_CM_HMAC_SHA1_80", "only-AES_192_CM_HMAC_SHA1_32",
	"only-AES_CM_128_HMAC_SHA1_80", "only-AES_CM_128_HMAC_SHA1_32", "only-F8_128_HMAC_SHA1_80",
	"only-F8_128_HMAC_SHA1_32", "no-NULL_HMAC_SHA1_80", "no-NULL_HMAC_SHA1_32"}

// sdesOff is the SDES option of g2.cfg with WITH_DTLS: the relay offers no SDES
// key beside its DTLS fingerprint.
var sdesOff = []string{"off"}

// branchDelete is a delete that names a via-branch, whose side alone it deletes.
const branchDelete = "branch delete"

// ngDeadline bounds the wait for a reply from when the gate reads the
// request (longer in some tests); Kamailio waits 1000 ms by default.
var ngDeadline = 500 * time.Millisecond

// ngDrain and ngDeadline together bound the wait for a reply from when the
// gate sends the request.
const ngDrain = 2 * time.Second

// barrierHold is how long a round of the barrier starts queries for.
const barrierHold = 100 * time.Millisecond

// Journal records a request, a call and a re-INVITE may need.
const (
	recordsPerRequest  = 3                                          // request, unknown, reply
	recordsPerDelete   = 7                                          // not sent, request, unknown, reply, gone, tombstone set and clear
	recordsPerCall     = 2*recordsPerRequest + recordsPerDelete + 1 // offer, answer, delete, dropped by RTPengine
	recordsPerReinvite = 4 * recordsPerRequest                      // offer, answer, both sent again after a failure
)

// draKeys are the keys the gate checks and does not send on.
var draKeys = []string{"dra-claim-uid", "dra-op", "dra-proto", "dra-relay-epoch", "dra-request-id"}

// rollbackPrefix starts a rollback query's call-id: RTPengine itself knows no such call.
const rollbackPrefix = "dra-rollback:"

// epochGate is the gate of one epoch under protocol 2. It answers ping
// itself, checks the dra-* keys of each other request against its Claim
// UID and epoch, and sends the request on without them, under a cookie of
// its own. A request ID is sent once; the gate answers it again from done,
// a delete with its outcome alone.
// A request still queued at its deadline is not sent, but a delete is owed
// and the gate sends it itself, and so is a rollback, unless an offer of the
// other side waits for its answer; past the deadline a request in the
// journal has an unknown outcome, and is still sent. Without its reply
// within the deadline and the drain from the send, the framing is unknown too.
// What may change RTPengine's state is in the journal before it is sent.
// Once its admission is closed, it refuses the first offer of a call, and
// a later one of a call that RTPengine does not have.
type epochGate struct {
	mu              sync.Mutex    // the serialization point: a request, or a step of the drain
	closed          bool          // admission
	sealed          bool          // the journal, after the drain's barrier
	ended           error         // of the request that ended the gate
	full            chan struct{} // closed when the journal had no room for a call
	claim           string
	epoch           ids.EpochID
	backend         ngBackend
	journal         ngJournal
	deadline, drain time.Duration
	sent            int // requests sent, which number the cookies
	done            map[string]result
	calls           map[string]*callState
	now             func() time.Time
	purges          []purge  // in the order of their times
	unoffered       []purge  // the same, of the calls whose delete came before any offer
	held            []dict   // its own deletes that a fault point kept back
	rtp             rtpStats // of the calls whose delete RTPengine accepted
}

// sipT1 is SIP's T1 for the v0.1 profile, until the relay's configuration sets it.
const sipT1 = 500 * time.Millisecond

// purgeAfter is 64 times T1, the longest a callee sends a 2xx again.
const purgeAfter = 64 * sipT1

// unofferedFor is twice g2.cfg's delmax, for which Kamailio records no second delete of a call.
const unofferedFor = 20 * time.Minute

// A purge drops the results of a call's offers and answers at a time, or a
// call that no offer reached.
type purge struct {
	at   time.Time
	call string
}

// callState is what the gate keeps of a call-id it has seen.
type callState struct {
	offered    bool           // an offer went to RTPengine
	until      time.Time      // when the gate forgets it, if no offer came before its delete
	room       int            // journal records reserved for its offers and answers
	deleteRoom int            // for its delete and "no such call", which nothing else may use
	deleted    any            // the outcome of its delete
	gone       bool           // a query after the delete found no such call
	tombstone  bool           // its first offer's outcome is unknown, and no delete settled it yet
	answering  bool           // the last of its offers and answers sent on is an offer
	pending    []string       // from-tags of its offers that wait for an answer
	ids        []string       // of its offers and answers in done
	branches   map[string]any // via-branches its offers reached, to the outcome of each one's delete
	answered   []string       // via-branches of its answers
}

// open reports whether an offer reached c and nothing says that c ended.
func (c *callState) open() bool { return c.offered && !c.gone && !accepted(c.deleted) }

// pool returns the room that the records of a request with command cmd use.
func (c *callState) pool(cmd string) *int {
	if cmd == "delete" {
		return &c.deleteRoom
	}
	return &c.room
}

// ngJournal is what the gate needs of its journal.
type ngJournal interface {
	Reserve(n int) error
	Release(n int)
	Append(r journal.Record) error
	Sync() error
	Seal(epoch string) (journal.Record, error)
	Terminate(epoch, cause string) (journal.Record, error)
	Stats() journal.Stats
}

// newEpochGate returns the gate of epoch for claim, with the default bounds.
func newEpochGate(claim string, epoch ids.EpochID, backend ngBackend, j *journal.Journal) *epochGate {
	return &epochGate{full: make(chan struct{}), claim: claim, epoch: epoch, backend: backend, journal: j, deadline: ngDeadline, drain: ngDrain,
		done: map[string]result{}, calls: map[string]*callState{}, now: time.Now}
}

// closeAdmission closes the gate's admission (design L531) and returns
// the number of the last cookie before the close and the time of the
// close, read under the lock.
func (g *epochGate) closeAdmission() (int, time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	return g.sent, g.now()
}

// result is the reply to a request ID and the hash of its request.
type result struct {
	hash  [sha256.Size]byte
	reply any
}

// handle answers a request from Kamailio.
func (g *epochGate) handle(req *ngRequest) (err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	// The gate ends on any other error than errOverRequest, which comes before
	// the journal; what it has journaled must reach the disk.
	defer func() {
		if err != nil && !errors.Is(err, errOverRequest) {
			err = errors.Join(err, g.journal.Sync())
			g.ended = err
		}
	}()
	cmd, id, d, err := g.check(req.v)
	if err != nil {
		req.reply(g.refuse(err))
		return nil
	}
	if err := g.sendHeld(); err != nil {
		return err
	}
	if cmd == "ping" {
		req.reply(dict{{"result", "pong"}})
		return nil
	}
	g.purge()
	h := payloadHash(cmd, d)
	if r, ok := g.done[id]; ok {
		if r.hash != h {
			req.reply(g.refuse(fmt.Errorf("request ID %q reused with other content", id)))
			return nil
		}
		req.reply(r.reply)
		return nil
	}
	call := value(d, "call-id")
	r, err := g.screen(cmd, call, value(d, "via-branch"))
	if err != nil {
		return err
	}
	if r != nil {
		req.reply(r)
		return nil
	}
	// Kamailio has heard that it was not sent; a copy that comes later is
	// a new attempt. A delete is the gate's to send now, and so is a
	// rollback, of which Kamailio has heard nothing, unless an offer of the
	// other side waits for its answer.
	if !req.take() && (cmd != "rollback" || g.otherOffer(call, value(d, "from-tag"))) {
		g.backend.log.Warn("NG request not sent: its deadline passed in the queue", "request", id)
		if cmd == "delete" {
			return g.resend(id, d)
		}
		return nil
	}
	if cmd == "offer" && g.calls[call] == nil {
		if err := fault.Point(fault.GateOfferAdmitted); err != nil {
			return err
		}
	}
	return g.forward(req, cmd, id, d)
}

// resend journals the delete with ID id and keys d as not sent, and sends
// it: RTPengine may hold the call, so the gate owes it the delete, under a
// tombstone as after a first offer with an unknown outcome.
func (g *epochGate) resend(id string, d dict) error {
	rec := journal.Record{Kind: journal.NotSent, ID: id, CallID: value(d, "call-id"), FromTag: value(d, "from-tag"), ToTag: value(d, "to-tag")}
	if err := g.record("delete", rec); err != nil {
		return err
	}
	if err := g.tombstone(rec, true); err != nil {
		return err
	}
	return g.forward(&ngRequest{send: func(any) {}}, "delete", id, d)
}

// forward journals and sends req, the request cmd with ID id and keys d,
// and answers it with RTPengine's reply. No one waits for the reply to a
// delete the gate sends itself; one for a first offer has no ID.
func (g *epochGate) forward(req *ngRequest, cmd, id string, d dict) error {
	call := value(d, "call-id")
	cookie := g.cookie()
	msg, err := encodeRequest(cookie, d)
	if err != nil {
		return err
	}
	rec := journal.Record{ID: id, CallID: call, FromTag: value(d, "from-tag"), ToTag: value(d, "to-tag")}
	initial := cmd == "offer" && g.calls[call] == nil
	// A query only reads RTPengine's state.
	journaled := cmd != "query"
	if journaled {
		if err := g.reserve(cmd, call); err != nil {
			req.reply(g.refuse(err))
			return nil
		}
		rec.Kind, rec.Digest = journal.Request, sha256.Sum256(msg)
		request := rec
		request.Result = cmd
		if err := g.record(cmd, request); err != nil {
			return err
		}
		if err := g.journal.Sync(); err != nil {
			return err
		}
	}
	if initial {
		if err := fault.PointCall(fault.GateOfferBeforeExchange, cmd, call); err != nil {
			return err
		}
	}
	// However long the sync took, the stream is framed until the send.
	sent := time.Now()
	if err := g.backend.conn.SetDeadline(sent.Add(g.deadline + g.drain)); err != nil {
		return err
	}
	var r any
	if _, err = g.backend.conn.Write(msg); err == nil {
		if cmd == "rollback" {
			if ferr := fault.PointCall(fault.GateRollbackReplyHeld, cmd, call); ferr != nil {
				return ferr
			}
		}
		r, err = g.backend.reply(cookie)
	}
	if initial && err == nil {
		if ferr := fault.PointCall(fault.GateOfferReplyHeld, cmd, call); ferr != nil {
			return ferr
		}
		switch ferr := fault.Point(fault.GateOfferReplyLost); {
		case errors.Is(ferr, fault.ErrDrop):
			r, err = g.backend.reply(cookie)
		case ferr != nil:
			return ferr
		}
	}
	// Past the deadline Kamailio heard that the outcome is unknown; the
	// reply is still recorded.
	late := !req.stop()
	switch {
	// On a loaded host the timer may not have answered when the drain
	// ends: answer for it. If it has, this sends nothing.
	case errors.Is(err, os.ErrDeadlineExceeded):
		req.expire(g.deadline)
	case late || err == nil || errors.Is(err, errReplyOver):
		// Answered by the timer, or below.
	// The gate ends on err, but an error lets Kamailio try the next set at once.
	case !req.quiet:
		req.send(errorReply(fmt.Errorf("NG backend: %w, outcome unknown", err)))
	}
	if journaled {
		if jerr := g.settle(cmd, rec, r, late || err != nil); jerr != nil {
			return errors.Join(err, jerr)
		}
	}
	// RTPengine may hold a call that Kamailio takes as failed.
	if initial && (late || err != nil) {
		if jerr := g.tombstone(rec, true); jerr != nil {
			return errors.Join(err, jerr)
		}
	}
	if errors.Is(err, errReplyOver) {
		r, err = errorReply(err), nil
	}
	if err != nil {
		return err
	}
	// The gate deletes the call, so a copy of the offer must not get its SDP.
	if initial && late {
		r = unknownReply(g.deadline)
	}
	if cmd == "rollback" {
		r = g.rolledBack(id, r, time.Since(sent))
	}
	kept := r
	if cmd == "delete" || cmd == branchDelete {
		kept = outcome(r)
	}
	if journaled && id != "" {
		g.done[id] = result{payloadHash(cmd, d), kept}
	}
	switch c := g.calls[call]; {
	case cmd == "delete":
		c.deleted = kept
		// A branch's delete is not added: this reply has its streams too.
		if accepted(r) {
			g.rtp.add(r)
		}
		g.purges = append(g.purges, purge{g.now().Add(purgeAfter), call})
		if c.tombstone && accepted(r) {
			if err := g.tombstone(rec, false); err != nil {
				return err
			}
		}
		// After its delete the call takes no offer or answer; a query may
		// still find it gone and clear its tombstone.
		keep := 1
		if c.tombstone {
			keep++
		}
		g.journal.Release(c.room + c.deleteRoom - keep)
		c.room, c.deleteRoom = 0, keep
	case journaled:
		c.ids = append(c.ids, id)
		// A refused rollback leaves the room to the restore after it.
		if cmd == "offer" || cmd == "answer" {
			c.answering = cmd == "offer"
		}
		switch from := value(d, "from-tag"); {
		case cmd == "offer" && !slices.Contains(c.pending, from):
			c.pending = append(c.pending, from)
		case (cmd == "answer" || cmd == "rollback") && accepted(r):
			c.pending = nil
		}
		c.branch(cmd, value(d, "via-branch"), kept)
	case c.deleted != nil:
		if err := g.gone(rec, r); err != nil {
			return err
		}
	}
	if late {
		g.backend.log.Warn("NG reply after the deadline, recorded", "request", id)
	} else {
		req.send(r)
	}
	if !initial || !g.calls[call].tombstone {
		return nil
	}
	// RTPengine may hold the call; the connection is free to delete it now.
	del := dict{{"command", "delete"}, {"call-id", call}, {"from-tag", rec.FromTag}}
	switch err := fault.PointCall(fault.GateOwnDeleteHeld, "delete", call); {
	case errors.Is(err, fault.ErrHold):
		g.held = append(g.held, del)
		return nil
	case err != nil:
		return err
	}
	return g.forward(&ngRequest{send: func(any) {}}, "delete", "", del)
}

// sendHeld sends the deletes that gate/own-delete-held kept back, once
// the point releases them: RTPengine still gets one delete per call-id,
// and none after the seal.
func (g *epochGate) sendHeld() error {
	for len(g.held) > 0 && fault.Released(fault.GateOwnDeleteHeld) {
		del := g.held[0]
		g.held = g.held[1:]
		if call := value(del, "call-id"); g.calls[call].deleted != nil || g.sealed {
			g.backend.log.Info("held delete dropped", "callID", call, "sealed", g.sealed)
			continue
		}
		if err := g.forward(&ngRequest{send: func(any) {}}, "delete", "", del); err != nil {
			return err
		}
	}
	return nil
}

// cookie returns the cookie of the next request the gate sends. RTPengine
// answers a cookie it has seen from its cache.
func (g *epochGate) cookie() string {
	g.sent++
	return g.epoch.String() + "-" + strconv.Itoa(g.sent)
}

// barrier reports, under the gate's lock, whether the drain may end
// (design L541): admission is closed, no call of the epoch is left in the
// journal without an accepted delete or a query that found it gone, no
// tombstone is left, and RTPengine has no call. It asks RTPengine with a
// list of up to limit calls, more than the block can hold, and returns
// the answer.
// A call RTPengine dropped on its own, with no delete, ends in the
// journal once its query and the list both miss it (design L544). A
// round starts no query after its first once it has run for barrierHold,
// so an NG request waits for at most the list, barrierHold and one query;
// the calls left are asked for in later rounds, in the map's random order.
func (g *epochGate) barrier(limit int64) (string, bool, error) {
	if !g.closed {
		return "", false, nil
	}
	start := time.Now()
	// A reply too large to keep tells nothing, and the stream is still framed.
	r, err := g.ask(dict{{"command", "list"}, {"limit", limit}})
	if errors.Is(err, errReplyOver) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("list: %w", err)
	}
	d, _ := r.(dict)
	answer := string(appendValue(nil, r))
	calls, ok := get(d, "calls").([]any)
	if value(d, "result") != "ok" || !ok {
		return answer, false, nil
	}
	ended, fullPage := true, int64(len(calls)) >= limit
	queried := false
	for call, c := range g.calls {
		if !c.open() {
			ended = ended && !c.tombstone
			continue
		}
		// Only a call the list misses, when not a full page, may be gone.
		if fullPage || slices.Contains(calls, any(call)) || queried && time.Since(start) >= barrierHold {
			ended = false
			continue
		}
		queried = true
		q, err := g.ask(dict{{"command", "query"}, {"call-id", call}})
		if errors.Is(err, errReplyOver) {
			ended = false
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("query: %w", err)
		}
		rec := journal.Record{CallID: call}
		switch {
		case c.deleted != nil:
			err = g.gone(rec, q)
		case unknownCallID(q):
			rec.Kind, rec.Result, rec.Digest = journal.Dropped, "error", sha256.Sum256(appendValue(nil, q))
			err = g.record("delete", rec)
			// Its delete is answered ok, and no offer or answer may bring it back.
			c.deleted, c.gone = dict{{"result", "ok"}}, true
		}
		if err != nil {
			return "", false, err
		}
		ended = ended && c.gone && !c.tombstone
	}
	return answer, ended && len(calls) == 0, nil
}

// openCalls returns how many calls are open, and how many of those have an
// offer that waits for its answer.
func (g *epochGate) openCalls() (calls, unanswered int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.calls {
		if !c.open() {
			continue
		}
		calls++
		if c.answering {
			unanswered++
		}
	}
	return calls, unanswered
}

// drained checks the barrier and, once it holds, seals the journal in
// the same step at the serialization point (design L545). It returns the
// seal and RTPengine's answer to the barrier's list. A gate that a request
// ended is not drained, though the drain may get the lock after it.
func (g *epochGate) drained(limit int64) (journal.Record, string, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended != nil {
		return journal.Record{}, "", false, fmt.Errorf("the gate has ended: %w", g.ended)
	}
	if err := g.sendHeld(); err != nil {
		return journal.Record{}, "", false, err
	}
	answer, ok, err := g.barrier(limit)
	if err != nil || !ok {
		return journal.Record{}, answer, false, err
	}
	seal, err := g.journal.Seal(g.epoch.String())
	if err != nil {
		return journal.Record{}, answer, false, err
	}
	g.sealed = true
	return seal, answer, true, nil
}

// terminate writes the journal's termination record for cause at the
// serialization point, unless the journal is sealed: after the seal the
// relay only waits for the node's OK.
func (g *epochGate) terminate(cause error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sealed {
		return nil
	}
	_, err := g.journal.Terminate(g.epoch.String(), cause.Error())
	return err
}

// ask sends RTPengine the gate's own request d, which only reads its
// state, and returns the reply.
func (g *epochGate) ask(d dict) (any, error) {
	cookie := g.cookie()
	msg, err := encodeRequest(cookie, d)
	if err != nil {
		return nil, err
	}
	// As in forward: only past the drain is the framing unknown.
	if err := g.backend.conn.SetDeadline(time.Now().Add(g.deadline + g.drain)); err != nil {
		return nil, err
	}
	return g.backend.exchange(cookie, msg)
}

// otherOffer reports whether an offer of call that did not come from from
// waits for its answer.
func (g *epochGate) otherOffer(call, from string) bool {
	return slices.ContainsFunc(g.calls[call].pending, func(tag string) bool { return tag != from })
}

// rolledBack logs RTPengine's reply r to the rollback with ID id and its
// round trip, and returns Kamailio's: ok only when a checkpoint was restored.
func (g *epochGate) rolledBack(id string, r any, rtt time.Duration) any {
	d, _ := r.(dict)
	n := get(d, "rolled-back")
	g.backend.log.Info("NG rollback", "request", id, "rolled-back", n, "rtt", rtt)
	switch {
	case n == int64(1):
		return dict{{"result", "ok"}}
	case value(d, "result") == "ok":
		return errorReply(errors.New("nothing rolled back"))
	}
	return r
}

// accepted reports whether reply accepts a delete: ok, with no warning
// that RTPengine had no such call.
func accepted(reply any) bool {
	d, _ := reply.(dict)
	return value(d, "result") == "ok" && value(d, "warning") == ""
}

// outcome returns what the gate keeps of RTPengine's reply to a delete for
// the rest of the epoch: not the call's statistics, which take kilobytes.
func outcome(reply any) dict {
	d, _ := reply.(dict)
	var kept dict
	for _, e := range d {
		if slices.Contains([]string{"error-reason", "result", "warning"}, e.key) {
			kept = append(kept, e)
		}
	}
	return kept
}

// reserve keeps journal room for a request's records. A first offer takes
// its call's and a later one its re-INVITE's; an answer or a delete uses
// its own part of the call's room and reserves more only when that is used.
// An offer before the answer to the last one sends that exchange again, as
// after a rejected re-INVITE, and uses the room left while it covers the
// offer and its answer.
func (g *epochGate) reserve(cmd, call string) error {
	c := g.calls[call]
	if c == nil {
		if err := g.journal.Reserve(recordsPerCall); err != nil {
			// The relay drains once no other call fits (design L224).
			if errors.Is(err, journal.ErrFull) && !g.closed {
				g.closed = true
				close(g.full)
			}
			return err
		}
		g.calls[call] = &callState{offered: true, room: 2 * recordsPerRequest, deleteRoom: recordsPerDelete + 1}
		return nil
	}
	n := 0
	switch {
	case cmd == "offer" && (!c.answering || c.room < 2*recordsPerRequest):
		n = recordsPerReinvite
	case *c.pool(cmd) < recordsPerRequest:
		n = recordsPerRequest
	}
	if err := g.journal.Reserve(n); err != nil {
		return err
	}
	*c.pool(cmd) += n
	return nil
}

// screen answers a request that RTPengine must not get, by what the gate
// knows of its call-id and via-branch b; it returns nil for a request to
// send. RTPengine gets one delete per call-id, none for a call no offer
// reached, and after it no offer or answer: those would bring the call
// back. An answer or query for a call-id the epoch never saw, or has
// forgotten, means the gate lost its state: Kamailio sends one only after an
// accepted offer. After the seal, only a delete of a call that is not open
// is answered.
func (g *epochGate) screen(cmd, call, b string) (any, error) {
	c := g.calls[call]
	switch {
	case c == nil && cmd == "delete":
		g.calls[call] = &callState{deleted: dict{{"result", "ok"}}}
		g.keepUnoffered(call)
		return g.calls[call].deleted, nil
	case (cmd == "delete" || cmd == branchDelete) && c != nil && c.deleted != nil:
		if !c.offered {
			g.keepUnoffered(call)
		}
		return c.deleted, nil
	case g.sealed:
		// Nothing more may reach the journal or RTPengine (design L545).
		return g.refuse(errors.New("journal sealed: the relay drained")), nil
	case c == nil && cmd == branchDelete:
		return g.refuse(fmt.Errorf("%s for call-id %q, which this epoch never saw", cmd, call)), nil
	case c == nil && cmd != "offer":
		return nil, fmt.Errorf("%s for call-id %q, which this epoch never saw: the gate's state is lost", cmd, call)
	case c == nil && g.closed:
		return g.refuse(errors.New("admission closed: the relay drains")), nil
	case c == nil:
		return nil, nil
	case c.deleted == nil:
		if r := g.screenBranch(cmd, c, b); r != nil || cmd != "offer" || !g.closed {
			return r, nil
		}
		return g.screenReoffer(call)
	case cmd == "query" && c.offered:
		return nil, nil
	}
	return g.refuse(fmt.Errorf("%s for a call-id already deleted", cmd)), nil
}

// screenReoffer is screen for an offer of the open call once admission is
// closed. RTPengine makes a new session for an offer of a call it refused
// before or dropped on its own, so it gets one only for a call it has.
func (g *epochGate) screenReoffer(call string) (any, error) {
	r, err := g.ask(dict{{"command", "query"}, {"call-id", call}})
	// A reply too large to keep is a call's.
	if err != nil && !errors.Is(err, errReplyOver) {
		return nil, fmt.Errorf("query: %w", err)
	}
	if unknownCallID(r) {
		return g.refuse(errors.New("admission closed: RTPengine has no such call")), nil
	}
	return nil, nil
}

// keepUnoffered keeps call, which no offer reached, for unofferedFor from
// this delete on.
func (g *epochGate) keepUnoffered(call string) {
	until := g.now().Add(unofferedFor)
	g.calls[call].until = until
	g.unoffered = append(g.unoffered, purge{until, call})
}

// screenBranch is screen for a request on via-branch b of the open call c.
// RTPengine deletes a branch by its via-branch only if an offer reached it;
// else it deletes the caller's side, and so the call. The gate also keeps
// every answered branch, and after a branch's delete no offer or answer
// may bring it back.
func (g *epochGate) screenBranch(cmd string, c *callState, b string) any {
	reply, offered := c.branches[b]
	switch {
	case reply != nil && cmd == branchDelete:
		return reply
	case reply != nil && cmd != "query":
		return g.refuse(fmt.Errorf("%s for a via-branch already deleted", cmd))
	case cmd != branchDelete:
		return nil
	case !offered:
		return g.refuse(fmt.Errorf("delete of via-branch %q, which no offer reached", b))
	case len(c.answered) == 0 || slices.Contains(c.answered, b):
		return g.refuse(fmt.Errorf("delete of via-branch %q, while no other branch is answered", b))
	}
	return nil
}

// branch keeps what reply r to the request cmd on via-branch b tells of
// the call's branches.
func (c *callState) branch(cmd, b string, r any) {
	d, _ := r.(dict)
	switch {
	case b == "":
	case cmd == branchDelete:
		c.branches[b] = r
	case value(d, "result") != "ok":
	case cmd == "answer":
		c.answered = append(c.answered, b)
	case cmd == "offer":
		if c.branches == nil {
			c.branches = map[string]any{}
		}
		if _, ok := c.branches[b]; !ok {
			c.branches[b] = nil
		}
	}
}

// record writes rec from the room of its call's request cmd, to be synced later.
func (g *epochGate) record(cmd string, rec journal.Record) error {
	if err := g.journal.Append(rec); err != nil {
		return err
	}
	*g.calls[rec.CallID].pool(cmd)--
	return nil
}

// release gives back the room of a record of a call's request cmd that cannot come.
func (g *epochGate) release(cmd, call string) {
	g.journal.Release(1)
	*g.calls[call].pool(cmd)--
}

// settle records what came of the request rec: whether its outcome was
// unknown at some point, and its reply, if any. RTPengine answers a delete
// for a call it does not have with ok and a warning, so a delete answered
// with a warning has an unknown outcome too.
func (g *epochGate) settle(cmd string, rec journal.Record, reply any, unknown bool) error {
	d, ok := reply.(dict)
	warned := value(d, "warning") != ""
	if unknown || warned && cmd == "delete" {
		rec.Kind = journal.Unknown
		if err := g.record(cmd, rec); err != nil {
			return err
		}
	} else {
		g.release(cmd, rec.CallID)
	}
	if !ok {
		g.release(cmd, rec.CallID)
		return nil
	}
	rec.Kind, rec.Result, rec.Warning, rec.Digest = journal.Reply, value(d, "result"), warned, sha256.Sum256(appendValue(nil, d))
	return g.record(cmd, rec)
}

// unknownCallID reports whether reply says that RTPengine has no such call.
func unknownCallID(reply any) bool {
	d, _ := reply.(dict)
	return value(d, "result") == "error" && value(d, "error-reason") == "Unknown call-id"
}

// gone records that RTPengine no longer has a call it got the delete of,
// once, when a query for the call says so.
func (g *epochGate) gone(rec journal.Record, reply any) error {
	c := g.calls[rec.CallID]
	if c.gone || !unknownCallID(reply) {
		return nil
	}
	c.gone = true
	rec.Kind, rec.Result, rec.Digest = journal.Gone, "error", sha256.Sum256(appendValue(nil, reply))
	if err := g.record("delete", rec); err != nil || !c.tombstone {
		return err
	}
	return g.tombstone(rec, false)
}

// tombstone writes that the gate owes RTPengine a delete for rec's call,
// or, with set false, that the call's delete was accepted or it is gone.
func (g *epochGate) tombstone(rec journal.Record, set bool) error {
	rec.Kind, rec.Result, rec.Warning, rec.Digest = journal.TombstoneClear, "", false, [32]byte{}
	if set {
		rec.Kind = journal.TombstoneSet
	}
	if err := g.record("delete", rec); err != nil {
		return err
	}
	g.calls[rec.CallID].tombstone = set
	if !set {
		return nil
	}
	// A crash must not lose it: the call may be in RTPengine.
	return g.journal.Sync()
}

// get returns the value of key in d, or nil.
func get(d dict, key string) any {
	i := slices.IndexFunc(d, func(e entry) bool { return e.key == key })
	if i < 0 {
		return nil
	}
	return d[i].val
}

// value returns the string value of key in d, or "".
func value(d dict, key string) string {
	s, _ := get(d, key).(string)
	return s
}

// purge drops the results that purgeAfter has passed for. A request that
// comes with one of their IDs later counts as new, and is refused, since
// its call is deleted. A delete's result stays for the epoch, or for
// unofferedFor after the last one if no offer came before it.
func (g *epochGate) purge() {
	for len(g.purges) > 0 && !g.now().Before(g.purges[0].at) {
		c := g.calls[g.purges[0].call]
		for _, id := range c.ids {
			delete(g.done, id)
		}
		c.ids, g.purges = nil, g.purges[1:]
	}
	for len(g.unoffered) > 0 && !g.now().Before(g.unoffered[0].at) {
		// A later delete of the call has an entry of its own.
		if c := g.calls[g.unoffered[0].call]; c != nil && !g.now().Before(c.until) {
			delete(g.calls, g.unoffered[0].call)
		}
		g.unoffered = g.unoffered[1:]
	}
}

// refuse logs why the gate refuses a request and returns the reply to it.
func (g *epochGate) refuse(err error) dict {
	g.backend.log.Warn("NG request refused", "err", err)
	return errorReply(err)
}

// listOf reports whether v is a list of strings, each one of allowed.
func listOf(v any, allowed []string) bool {
	l, ok := v.([]any)
	return ok && !slices.ContainsFunc(l, func(v any) bool {
		s, ok := v.(string)
		return !ok || !slices.Contains(allowed, s)
	})
}

// payloadHash is what requests with one request ID share: their keys in
// sorted order, for a delete only call-id, from-tag and via-branch, since
// Kamailio sets a delete's sip-message-type from the message at hand.
func payloadHash(cmd string, d dict) [sha256.Size]byte {
	d = slices.Clone(d)
	if cmd == "delete" || cmd == branchDelete {
		d = slices.DeleteFunc(d, func(e entry) bool { return !slices.Contains([]string{"call-id", "from-tag", "via-branch"}, e.key) })
	}
	slices.SortFunc(d, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	return sha256.Sum256(appendValue(nil, d))
}

// check returns the command and request ID of req and req without its dra-*
// keys, or the rollback that req asks for, or why the gate refuses req. A
// delete that names a via-branch is the command branchDelete.
func (g *epochGate) check(req any) (cmd, id string, out dict, err error) {
	d, ok := req.(dict)
	if !ok {
		return "", "", nil, errors.New("request is not a dictionary")
	}
	keys := map[string]any{}
	for _, e := range d {
		if _, ok := keys[e.key]; ok {
			return "", "", nil, fmt.Errorf("key %q repeated", e.key)
		}
		keys[e.key] = e.val
		switch {
		case slices.Contains(ngKeys, e.key):
			out = append(out, e)
		case e.key == "flags":
			out = append(out, e)
		case e.key == "via-branch":
			if s, _ := e.val.(string); !viaBranch.MatchString(s) {
				return "", "", nil, fmt.Errorf("via-branch %q not allowed", e.val)
			}
			out = append(out, e)
		case e.key == "SDES":
			if !listOf(e.val, sdesOptions) && !listOf(e.val, sdesOff) {
				return "", "", nil, fmt.Errorf("SDES %v not allowed", e.val)
			}
			out = append(out, e)
		case !slices.Contains(draKeys, e.key):
			return "", "", nil, fmt.Errorf("key %q not allowed", e.key)
		}
	}
	cmd, _ = keys["command"].(string)
	flags := ngFlags
	if cmd == "offer" {
		flags = slices.Concat(ngFlags, offerFlags)
	}
	if f, ok := keys["flags"]; ok && !listOf(f, flags) {
		return "", "", nil, fmt.Errorf("flags %v not allowed", f)
	}
	if cmd == "ping" {
		return cmd, "", out, nil
	}
	if !slices.Contains(ngCommands, cmd) {
		return "", "", nil, fmt.Errorf("command %q not allowed", cmd)
	}
	if cmd == "delete" && keys["via-branch"] != nil {
		// RTPengine would delete the to-tag's side.
		if keys["to-tag"] != nil {
			return "", "", nil, errors.New("delete with via-branch and to-tag not allowed")
		}
		cmd = branchDelete
	}
	if keys["dra-proto"] != "2" {
		return "", "", nil, fmt.Errorf("dra-proto %v not supported", keys["dra-proto"])
	}
	if keys["dra-claim-uid"] != g.claim || keys["dra-relay-epoch"] != g.epoch.String() {
		return "", "", nil, fmt.Errorf("claim %v, epoch %v not this gate's", keys["dra-claim-uid"], keys["dra-relay-epoch"])
	}
	for _, k := range []string{"dra-request-id", "call-id", "from-tag"} {
		if s, _ := keys[k].(string); s == "" {
			return "", "", nil, fmt.Errorf("no %s", k)
		}
	}
	id, _ = keys["dra-request-id"].(string)
	if _, ok := keys["dra-op"]; !ok {
		return cmd, id, out, nil
	}
	// Kamailio 6.1.6 has no rollback function: g2.cfg asks with a query.
	call, ok := strings.CutPrefix(keys["call-id"].(string), rollbackPrefix)
	to, _ := keys["to-tag"].(string)
	switch {
	case cmd != "query" || keys["dra-op"] != "rollback":
		return "", "", nil, fmt.Errorf("dra-op %v on %s not allowed", keys["dra-op"], cmd)
	case !ok:
		return "", "", nil, fmt.Errorf("rollback of call-id %q without the prefix %q", call, rollbackPrefix)
	case to == "":
		return "", "", nil, errors.New("rollback without to-tag")
	}
	return "rollback", id, dict{{"command", "rollback"}, {"call-id", call}, {"from-tag", keys["from-tag"]}, {"to-tag", to}}, nil
}
