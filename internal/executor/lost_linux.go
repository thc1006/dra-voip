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
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// noKey is the fault of htable.get for a key that is not in the table.
const noKey = "Key name doesn't exist in htable."

// unreadReason begins the admission reason while the record cannot be read.
const unreadReason = "the local record cannot be read"

// callsUnread ends the admission reason while the calls cannot be read, and
// relaysUnread while leftRelays fails.
const (
	callsUnread  = "new calls get 503 until the executor can read Kamailio's calls and evidence counters"
	relaysUnread = "new calls get 503 until the executor can list the SetAuthorities and RelayEpochs"
)

// The key unread of tok begins with unreadOpen if a read error of the record
// closed an open Kamailio, and with unreadClosed if it was closed already.
const (
	unreadOpen   = "open:"
	unreadClosed = "closed:"
)

// record loads the record of the Kamailio incarnation whose token Kamailio
// holds. Without a token Kamailio started empty, on a new install or after
// a restart, so the record starts a new incarnation, and a lost record is
// started anew: it commits to no term until the leader fences this
// incarnation with a term above the one it reads now. Once it finds the
// record lost, or not the one of the token, while Kamailio holds a token,
// it keeps Kamailio closed to new calls instead, marks the record lost at
// the ControlTerm's term, and returns the error that found it. While the
// file cannot be read, it keeps Kamailio closed and the file as it is.
func (e *Executor) record(ctx context.Context) (Record, error) {
	inc, err := e.incarnation(ctx)
	if err != nil {
		return Record{}, err
	}
	if inc == "" {
		e.lost = nil
	}
	cause := e.lost
	if cause == nil {
		r, err := e.load()
		if err != nil && !errors.Is(err, ErrRecordLost) {
			return Record{}, e.closeUnread(ctx, inc, err)
		}
		if lerr := e.judgeLowest(ctx, &r); lerr != nil && err == nil {
			return Record{}, lerr
		}
		if err == nil && r.Lost {
			err = fmt.Errorf("%w at term %d", ErrRecordLost, r.LostTerm)
		}
		if errors.Is(err, ErrRecordLost) && inc == "" {
			ct, terr := e.kube.ControlTerms.Get(ctx, e.kube.Term)
			if terr != nil {
				// Without the record, Kamailio stays closed.
				return Record{}, errors.Join(terr, e.setGate(ctx, 0))
			}
			relays, rerr := e.counted(ctx)
			unread := callsUnread
			if rerr == nil {
				var left []string
				left, rerr = e.leftRelays(ctx)
				relays, unread = append(relays, left...), relaysUnread
			}
			if rerr != nil {
				return Record{}, e.closeAdmission(ctx, errors.Join(err, rerr), "RecordLost",
					"the local record is lost; "+unread,
					"the local record is lost and auth_ready 0 is not confirmed; Kamailio may still admit new calls")
			}
			r, e.behind, err = Record{FenceAbove: ct.Spec.Term, Unmarked: append(r.Unmarked, relays...)}, nil, nil
		}
		if err == nil && inc != "" && inc != r.Incarnation {
			err = fmt.Errorf("%w: Kamailio holds token %s, the record %q", ErrRecordLost, inc, r.Incarnation)
		}
		if !errors.Is(err, ErrRecordLost) {
			e.foundLost = nil
			if err == nil && inc == "" {
				err = e.startIncarnation(ctx, &r)
			}
			return r, err
		}
		r, markErr := e.markLost(ctx, r)
		cause = errors.Join(err, markErr)
		if markErr == nil {
			e.lost, e.lostTerm, e.lostUID, e.lostNonce = err, r.LostTerm, r.TermUID, r.OldNonce
		}
	}
	return Record{}, e.closeAdmission(ctx, cause, "RecordLost",
		"the local record is lost; new calls get 503 until Kamailio restarts or an administrator recovers it",
		"the local record is lost and auth_ready 0 is not confirmed; sets that are candidates may still admit new calls")
}

// closeUnread keeps Kamailio, of incarnation inc, closed while err keeps the
// record from being read, and returns err. The key unread of tok tells that to
// Reopen, also of another executor, and has the lowest ControlTerm read since,
// which may be behind the record. A Kamailio that is closed without the mark
// unreadOpen, as for a ControlTerm behind the record, stays as it is.
func (e *Executor) closeUnread(ctx context.Context, inc string, err error) error {
	was, readErr := e.readUnread(ctx)
	// judgeLowest took it, and the record may not say so yet.
	if e.lowest == nil {
		e.lowest = e.behind
	}
	write := func(state string) error {
		mark := state + "::"
		if l := e.lowest; l != nil {
			mark = fmt.Sprintf("%s%d:%d:%s:%s", state, l.Spec.Term, l.Status.FenceAck.Term, l.UID, l.Spec.Recovery.Nonce)
		}
		// A mark that was not read may be unreadOpen or have a lower term.
		if mark == was || readErr != nil && (state == unreadClosed || !e.lowRead) {
			return readErr
		}
		was = mark
		return e.writeKey(ctx, "tok", "unread", mark)
	}
	state := unreadOpen
	if !strings.HasPrefix(was, unreadOpen) && !e.unread && inc != "" {
		if gate, gateErr := e.shv(ctx, "auth_ready"); gateErr == nil && gate == 0 {
			state = unreadClosed
		}
	}
	if state == unreadOpen {
		// Marked first: the executor may end right after the close.
		markErr := write(state)
		e.unread = markErr != nil
		err = e.closeAdmission(ctx, errors.Join(err, markErr), "RecordUnread", unreadReason+"; new calls get 503 until it can",
			unreadReason+" and auth_ready 0 is not confirmed; Kamailio may still admit new calls")
	}
	ct, ctErr := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if ctErr == nil {
		e.keepLowest(ct)
	}
	return errors.Join(err, ctErr, write(state))
}

// readUnread returns the key unread of tok, "" without one. The first time
// after the executor's start it takes lowest from it.
func (e *Executor) readUnread(ctx context.Context) (string, error) {
	v, _, err := e.get(ctx, "tok", "unread")
	if err != nil || e.lowRead {
		return v.Str, err
	}
	e.lowRead = true
	// Without a ControlTerm the mark has no terms.
	if f := strings.SplitN(v.Str, ":", 5); len(f) == 5 {
		term, terr := strconv.ParseInt(f[1], 10, 64)
		ack, aerr := strconv.ParseInt(f[2], 10, 64)
		if terr == nil && aerr == nil {
			ct := &v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: term, Recovery: v1alpha1.Recovery{Nonce: f[4]}}}
			ct.UID, ct.Status.FenceAck.Term = types.UID(f[3]), ack
			e.keepLowest(ct)
		}
	}
	return v.Str, nil
}

// keepLowest takes ct for lowest if its term is lower, or its fenceAck at the
// same term. Of two ControlTerms of one term, one is not the record's: lowest
// then has no UID.
func (e *Executor) keepLowest(ct *v1alpha1.ControlTerm) {
	l := e.lowest
	switch {
	case l == nil || ct.Spec.Term < l.Spec.Term:
		e.lowest = ct
	case ct.Spec.Term > l.Spec.Term || l.UID == "":
	case ct.UID != l.UID:
		ct.UID = ""
		e.lowest = ct
	case ct.Status.FenceAck.Term < l.Status.FenceAck.Term:
		e.lowest = ct
	}
}

// judgeLowest takes lowest for behind if it is behind r, the record that can
// be read again, and saves that. Else it removes it from Kamailio too: the
// term of r may rise.
func (e *Executor) judgeLowest(ctx context.Context, r *Record) error {
	if e.lowRead && e.lowest == nil {
		return nil
	}
	was, err := e.readUnread(ctx)
	if err != nil {
		return err
	}
	switch {
	case e.lowest == nil:
	case r.behind(e.lowest):
		if e.behind == nil {
			e.behind = e.lowest
		}
		// If the save fails, checkTerm tries it again.
		if b := *r; !r.TermBehind && e.saveBehind(&b) == nil {
			*r = b
		}
	case e.unread || strings.HasPrefix(was, unreadOpen):
		err = e.writeKey(ctx, "tok", "unread", unreadOpen+"::")
	default:
		err = e.clearUnread(ctx)
	}
	if err == nil {
		e.lowest = nil
	}
	return err
}

// clearUnread removes the mark of closeUnread from Kamailio.
func (e *Executor) clearUnread(ctx context.Context) error {
	e.unread = false
	_, marked, err := e.get(ctx, "tok", "unread")
	if err != nil || !marked {
		return err
	}
	_, err = e.ctl.Call(ctx, "htable.delete", "tok", "unread")
	return err
}

// markLost replaces the record by one that says it is lost at the
// ControlTerm's term, so that a restarted executor knows that term too,
// and returns it. It keeps the relays of r, which is empty if the record does
// not load, and adds those of counted and leftRelays, also to a record that
// says so already.
// On an error, the next try writes the same term.
func (e *Executor) markLost(ctx context.Context, r Record) (Record, error) {
	// The API server may be slow. closeAdmission reports an error of this.
	_ = e.setGate(ctx, 0)
	if !r.Lost {
		if e.foundLost == nil {
			ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
			if err != nil {
				return Record{}, err
			}
			e.foundLost = ct
		}
		ct := e.foundLost
		r = Record{TermUID: ct.UID, Lost: true, LostTerm: ct.Spec.Term, OldNonce: ct.Spec.Recovery.Nonce, Unmarked: r.relays()}
		// Kamailio closed when the ControlTerm was found behind, not now.
		if e.behind != nil {
			r.OldNonce = e.behind.Spec.Recovery.Nonce
		}
	}
	relays, err := e.counted(ctx)
	left, lerr := e.leftRelays(ctx)
	r.Unmarked = compact(slices.Concat(r.Unmarked, relays, left))
	return r, errors.Join(err, lerr, e.save(r))
}

// counted returns the relays that Kamailio has a live call or evidence
// counters of, and with an error those it could read. A set gets the
// counters before it is a candidate. A restart of Kamailio clears them, but
// restores the calls.
func (e *Executor) counted(ctx context.Context) ([]string, error) {
	evo, err := e.dump(ctx, "evo")
	calls, bad, werr := e.walk(ctx)
	if werr == nil {
		e.warnNoRelay(ctx, bad)
	}
	var relays []string
	add := func(t tuple) {
		relays = append(relays, relayOf(v1alpha1.SetAuthoritySpec{ClaimUID: t.claim, Epoch: t.epoch}))
	}
	for k := range evo {
		if t, ok := parseTuple(strings.Split(k, ":")); ok {
			add(t)
		}
	}
	for t := range calls {
		add(t)
	}
	return relays, errors.Join(err, werr)
}

// leftRelays returns the relays that are neither registered nor marked and
// that an acknowledged SetAuthority names, or that none names and that drain
// or have ended. A lost record may lack them, also once it is marked lost.
func (e *Executor) leftRelays(ctx context.Context) ([]string, error) {
	sets, err := e.allSets(ctx)
	if err != nil {
		return nil, err
	}
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var relays []string
	for _, re := range l.Items {
		relay := relayOfEpoch(&re)
		i := slices.IndexFunc(sets.Items, func(sa v1alpha1.SetAuthority) bool {
			return sa.Spec.SetID == re.Spec.SetID && relayOf(sa.Spec) == relay
		})
		left := re.Status.Node.Phase != "Registrable"
		if i >= 0 {
			left = !neverCandidate(&sets.Items[i], Record{})
		}
		if left && unmarked(&re) {
			relays = append(relays, relay)
		}
	}
	return relays, nil
}

// warnNoRelay records a Warning Event if the number n of live calls that name
// no relay changed. One that fails is tried again at the next read.
func (e *Executor) warnNoRelay(ctx context.Context, n int64) {
	if n == e.noRelay {
		return
	}
	if n > 0 && e.kube.Warn(ctx, "CallWithoutRelay", fmt.Sprintf("%d live calls name no relay in their dialog variable dra", n)) != nil {
		return
	}
	e.noRelay = n
}

// compact sorts relays and removes the duplicates.
func compact(relays []string) []string {
	slices.Sort(relays)
	return slices.Compact(relays)
}

// closeAdmission keeps Kamailio closed to new calls for cause, and says on
// the ControlTerm, with the closed or unconfirmed reason, and in a Warning
// Event of the given reason whether that is confirmed. It returns cause.
func (e *Executor) closeAdmission(ctx context.Context, cause error, event, closed, unconfirmed string) error {
	admission, reason := "Closed", closed
	gateErr := e.setGate(ctx, 0)
	if gateErr != nil {
		admission, reason = "ClosedUnconfirmed", unconfirmed
	}
	err := errors.Join(cause, gateErr)
	if reason == e.warned {
		e.closed = true
		return err
	}
	if reason != e.admission {
		if werr := e.writeAdmission(ctx, admission, reason); werr != nil {
			return errors.Join(err, werr)
		}
		e.admission = reason
	}
	e.closed = true
	if werr := e.kube.Warn(ctx, event, reason+": "+err.Error()); werr != nil {
		return errors.Join(err, werr)
	}
	e.warned = reason
	return err
}

// writeAdmission writes the admission state and its reason to the
// ControlTerm's status.
func (e *Executor) writeAdmission(ctx context.Context, admission, reason string) error {
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	ct.Status.Admission, ct.Status.AdmissionReason = admission, reason
	_, err = e.kube.ControlTerms.UpdateStatus(ctx, ct)
	return err
}

// setGate sets auth_ready to v and reads it back: Kamailio answers initial
// INVITEs with 503 unless it is 1.
func (e *Executor) setGate(ctx context.Context, v int32) error {
	e.closed = false
	if _, err := e.ctl.Call(ctx, "pv.shvSet", "auth_ready", "int", int(v)); err != nil {
		return err
	}
	got, err := e.shv(ctx, "auth_ready")
	if err != nil {
		return err
	}
	if got != v {
		return fmt.Errorf("auth_ready reads %d after it was set to %d", got, v)
	}
	switch {
	case v == 0 && e.gateClosed.IsZero():
		e.gateClosed = time.Now()
	case v == 1 && !e.gateClosed.IsZero():
		metrics.NewCallRecoverySeconds.Observe(time.Since(e.gateClosed).Seconds())
		e.gateClosed = time.Time{}
	}
	return nil
}

// shv reads the integer $shv(name).
func (e *Executor) shv(ctx context.Context, name string) (int32, error) {
	got, err := e.ctl.Call(ctx, "pv.shvGet", name)
	if err != nil {
		return 0, err
	}
	if len(got) != 1 {
		return 0, fmt.Errorf("%s reads %d values", name, len(got))
	}
	// A missing member reads as the int 0, so its name is checked too.
	if m := member(got[0], "value"); m.Name == "value" && m.Kind == binrpc.Int {
		return m.Int, nil
	}
	return 0, fmt.Errorf("%s reads %+v, not an int", name, got)
}
