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
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// incarnation returns the lifecycle token of Kamailio's incarnation, the
// value of boot, which the executor never removes. It returns "" for a new
// incarnation: without boot, as after a restart, or with a token that is
// not boot's, as one written as Kamailio restarted.
func (e *Executor) incarnation(ctx context.Context) (string, error) {
	inc, err := e.readIncarnation(ctx)
	e.readInc, e.readErr = inc, err
	if err != nil && e.ctlDown.IsZero() {
		e.ctlDown = time.Now()
	}
	return inc, err
}

func (e *Executor) readIncarnation(ctx context.Context) (string, error) {
	tok, opened, err := e.get(ctx, "tok", "token")
	if err != nil {
		return "", err
	}
	boot, ok, err := e.get(ctx, "tok", "boot")
	if err != nil || !ok || opened && tok.Str != boot.Str {
		return "", err
	}
	return boot.Str, nil
}

// startIncarnation starts r anew for a new incarnation of Kamailio: a
// token never used before, each set to apply again, no candidates and no
// admission counters, and Kamailio closed until it opens it, as the
// ControlTerm says. r also gets the relays of the calls that Kamailio
// restored. Kamailio holds the token under boot from now on, and under token
// once open.
func (e *Executor) startIncarnation(ctx context.Context, r *Record) error {
	if err := e.setGate(ctx, 0); err != nil {
		// Kamailio starts closed, but the ControlTerm may say the last
		// incarnation's Open. Only a ctl that answered the incarnation
		// read gets here; markUnknown judges one that answers nothing.
		reason := "Kamailio started a new incarnation and auth_ready 0 is not confirmed"
		if reason == e.admission {
			e.closed = true
			return err
		}
		werr := e.writeAdmission(ctx, "ClosedUnconfirmed", reason)
		if werr == nil {
			e.admission, e.closed = reason, true
		}
		return errors.Join(err, werr)
	}
	// Only a list refused for its size does not hold the incarnation back.
	relays, err := e.counted(ctx)
	refused, many := errors.AsType[*refusal](err)
	if err != nil && !many {
		return e.closeAdmission(ctx, err, "CallsUnread", "Kamailio started a new incarnation; "+callsUnread,
			"Kamailio started a new incarnation and auth_ready 0 is not confirmed")
	}
	inc := rand.Text()
	reason := "Kamailio started incarnation " + inc + "; new calls get 503 until every set is applied in it"
	if err := e.writeAdmission(ctx, "Closed", reason); err != nil {
		return err
	}
	e.admission, e.warned, e.closed = reason, "", true
	r.Unmarked = compact(append(r.Unmarked, relays...))
	r.Incarnation, r.Closed, r.Counted = inc, true, nil
	for id, a := range r.Sets {
		a.Pending = true
		r.Sets[id] = a
	}
	if err := e.save(*r); err != nil {
		return err
	}
	// A set may have been written as Kamailio restarted.
	if err := e.clearCandidates(ctx); err != nil {
		return err
	}
	// Fault 404 means there was no token to delete.
	_, err = e.ctl.Call(ctx, "htable.delete", "tok", "token")
	if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == 404 {
		err = nil
	}
	if err != nil {
		return err
	}
	if err := e.writeKey(ctx, "tok", "boot", r.Incarnation); err != nil || !many {
		return err
	}
	return e.kube.Warn(ctx, refused.reason, "the relays of the calls are not read for incarnation "+inc+": "+refused.Error())
}

// Reopen opens Kamailio to new calls when its record is closed, or when an
// error that kept the record from being read closed Kamailio, once the
// executor is fenced in this incarnation: it applies each SetAuthority
// again, takes each set that is still pending or of an older term out of the
// candidates, writes the token and sets auth_ready to 1 last. A ControlTerm
// behind the committed term keeps Kamailio closed.
func (e *Executor) Reopen(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.record(ctx)
	if err != nil {
		return err
	}
	if !r.Closed && !e.unread {
		if mark, err := e.readUnread(ctx); err != nil || !strings.HasPrefix(mark, unreadOpen) {
			return err
		}
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	if err := e.checkTerm(ctx, &r, ct); err != nil {
		return err
	}
	// Closed until each set is applied again.
	if !r.Closed {
		r.Closed = true
		if err := e.save(r); err != nil {
			return err
		}
	}
	if a := ct.Status.FenceAck; r.Term == 0 || !r.at(ct) || a.Term != r.Term || a.Incarnation != r.Incarnation {
		return fmt.Errorf("incarnation %s waits for a fence of term %d", r.Incarnation, ct.Spec.Term)
	}
	l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	refused := 0
	for _, sa := range l.Items {
		err := e.apply(ctx, sa.Spec.SetID)
		if err != nil && !errors.Is(err, errRefused) {
			return err
		}
		if err != nil {
			refused++
		}
	}
	// Apply may refuse a set before it loads its row.
	if err := e.loadWritten(ctx, r); err != nil {
		return err
	}
	inc := r.Incarnation
	if r, err = e.record(ctx); err != nil {
		return err
	}
	restarted := fmt.Errorf("kamailio restarted while incarnation %s opened", inc)
	if r.Incarnation != inc {
		return restarted
	}
	// No set that is pending or of an older term is a candidate when Kamailio
	// opens. It stays pending, so that Apply applies all of its revision.
	for _, id := range slices.Sorted(maps.Keys(r.Sets)) {
		a := r.Sets[id]
		if !a.Pending && (!a.Candidate || a.Term == r.Term) {
			continue
		}
		var s v1alpha1.SetAuthoritySpec
		_ = json.Unmarshal([]byte(a.Content), &s)
		s.Candidate, s.Revision = false, a.Revision
		a.Candidate, a.Pending = false, true
		r.Sets[id] = a
		// Saved first, so that Apply checks the relay again even if Reopen
		// ends here.
		err := e.save(r)
		if err == nil {
			err = e.put(ctx, &r, id, s)
		}
		if err != nil {
			return fmt.Errorf("set %d: not withdrawn: %w", id, err)
		}
	}
	// Kamailio opens with the sets of the term it was fenced at only.
	if ct, err = e.kube.ControlTerms.Get(ctx, e.kube.Term); err != nil {
		return err
	}
	if err := e.checkTerm(ctx, &r, ct); err != nil {
		return err
	}
	if !r.at(ct) {
		return fmt.Errorf("the ControlTerm changed, to term %d, while incarnation %s opened", ct.Spec.Term, inc)
	}
	if err := e.writeKey(ctx, "tok", "token", inc); err != nil {
		return err
	}
	// A restart just before the token leaves it in an empty Kamailio.
	if now, err := e.incarnation(ctx); err != nil || now != inc {
		return errors.Join(err, restarted)
	}
	if err := e.setGate(ctx, 1); err != nil {
		return err
	}
	// The record opens last, so that a failed write is tried again.
	reason := fmt.Sprintf("%d of %d sets are applied in incarnation %s", len(l.Items)-refused, len(l.Items), inc)
	if err := e.writeAdmission(ctx, "Open", reason); err != nil {
		return err
	}
	e.admission, e.warned = reason, ""
	r.Closed = false
	if err := e.save(r); err != nil {
		return err
	}
	if err := e.clearUnread(ctx); err != nil {
		return err
	}
	return e.kube.Note(ctx, "Opened", "Kamailio admits new calls: "+reason)
}
