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

package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Recover ends the record loss or TermBehind state on an administrator's
// recovery request, once voip-controller raised the ControlTerm's term
// above the request's term and, with a record of this ControlTerm, above
// the committed term. A request that names another ControlTerm is refused.
// The record keeps the ControlTerm's term when the state began, and the
// nonce of the request it held then. A request of an older term, or of
// that nonce, is refused. The terms of another ControlTerm than the
// record's are compared with the request alone. Recover clears the
// candidates, keeps the admission counters, and starts a closed record of
// the new term, which Fence and Reopen then fence, apply and open. That
// record has the available sets without a SetAuthority, and the relays that
// retire keeps or, after a loss, those of the lost record, of counted and,
// without a SetAuthority, of leftRelays.
func (e *Executor) Recover(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.record(ctx)
	if e.lost == nil && (err != nil || !r.TermBehind) {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	since, uid, old := r.BehindTerm, r.TermUID, r.OldNonce
	if e.lost != nil {
		since, uid, old = e.lostTerm, e.lostUID, e.lostNonce
	}
	same := uid == "" || ct.UID == uid
	q := ct.Spec.Recovery
	switch {
	case q.Nonce == "":
		return nil
	case q.UID != string(ct.UID):
		return fmt.Errorf("refused recovery %s: it names ControlTerm UID %q, not %q", q.Nonce, q.UID, ct.UID)
	case q.Nonce == old:
		return fmt.Errorf("refused recovery %s: the ControlTerm held it when Kamailio closed; write one with a new nonce", q.Nonce)
	case same && q.Term < since:
		return fmt.Errorf("refused recovery %s of term %d: Kamailio closed at term %d", q.Nonce, q.Term, since)
	case ct.Spec.Term <= q.Term:
		return fmt.Errorf("recovery %s waits for a term above %d", q.Nonce, q.Term)
	case same && ct.Spec.Term <= r.Term:
		return fmt.Errorf("recovery %s waits for a term above the committed %d", q.Nonce, r.Term)
	}

	// The counters stay: calls already admitted count in them.
	if err := e.clearCandidates(ctx); err != nil {
		return err
	}
	inc, err := e.incarnation(ctx)
	if err != nil {
		return err
	}
	// A restart ends the state by itself, in a new incarnation.
	if inc == "" {
		return errors.New("kamailio restarted during the recovery")
	}
	sets, err := e.unlistedSets(ctx, r)
	if err != nil {
		return err
	}
	for id := range r.Sets {
		r.retire(id)
	}
	if e.lost != nil {
		relays, err := e.counted(ctx)
		if err != nil {
			return err
		}
		gone, _, err := e.leftRelays(ctx)
		if err != nil {
			return err
		}
		last, err := e.load()
		if err != nil && !errors.Is(err, ErrRecordLost) {
			return err
		}
		r.Unmarked = slices.Concat(last.relays(), relays, gone)
	}
	if err := e.save(Record{Term: ct.Spec.Term, TermUID: ct.UID, Incarnation: inc, Closed: true, Sets: sets, Past: r.Past, Unmarked: r.Unmarked}); err != nil {
		return err
	}
	e.lost, e.foundLost, e.behind = nil, nil, nil
	return nil
}

// clearCandidates removes every key of cand, the list of the candidates
// first.
func (e *Executor) clearCandidates(ctx context.Context) error {
	if err := e.writeKey(ctx, "cand", "sets", ""); err != nil {
		return err
	}
	if _, err := e.ctl.Call(ctx, "htable.flush", "cand"); err != nil {
		return err
	}
	_, ok, err := e.get(ctx, "cand", "sets")
	if err == nil && ok {
		err = fmt.Errorf("cand sets: %w after htable.flush", errMismatch)
	}
	return err
}
