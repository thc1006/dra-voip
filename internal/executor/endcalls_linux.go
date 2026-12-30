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
	"cmp"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// An End is the executor's end of the calls of one tuple for request
// EndCalls of its SetAuthority, begun in Kamailio's incarnation
// Incarnation at Begun. Status is what it reports, and Dialogs what it did
// to each dialog of the tuple, by h_entry:h_id.
type End struct {
	ClaimUID    string                  `json:"claimUID"`
	Epoch       string                  `json:"epoch"`
	EndCalls    int64                   `json:"endCalls"`
	Incarnation string                  `json:"incarnation"`
	Begun       time.Time               `json:"begun"`
	Status      v1alpha1.EndCallsStatus `json:"status"`
	Dialogs     map[string]Ending       `json:"dialogs,omitempty"`
}

// An Ending is what the executor did to one dialog of call CallID: when it
// canceled the call's INVITE, and later ended it by RPC if it stayed
// unanswered; when it first read it answered, and whether it ended it by
// RPC since. Once the dialog ended, Told or NotTold says whether a caller
// given a 2xx got a BYE too.
type Ending struct {
	CallID     string    `json:"callID"`
	Canceled   time.Time `json:"canceled,omitzero"`
	Unanswered bool      `json:"unanswered,omitzero"`
	Answered   time.Time `json:"answered,omitzero"`
	Ended      bool      `json:"ended,omitzero"`
	Told       bool      `json:"told,omitzero"`
	NotTold    bool      `json:"notTold,omitzero"`
}

// shortWait is how long Kamailio has to end a call itself after the
// executor canceled its INVITE: on the callee's 487, or 4 s after an
// answer that crossed the cancel. ackWait is how long an answered call
// waits for its ACK before the executor ends it.
const (
	shortWait = 8 * time.Second
	ackWait   = 32 * time.Second
)

// beginEnd begins the end of calls that s.EndCalls asks for, once: it
// records the request, then marks s's tuple in endc for the route, read
// back. It refuses the request of a candidate.
func (e *Executor) beginEnd(ctx context.Context, r *Record, s v1alpha1.SetAuthoritySpec) error {
	if s.EndCalls == 0 {
		return nil
	}
	end, ok := r.Ends[s.SetID]
	if !ok || end.ClaimUID != s.ClaimUID || end.Epoch != s.Epoch || end.EndCalls != s.EndCalls {
		end = End{ClaimUID: s.ClaimUID, Epoch: s.Epoch, EndCalls: s.EndCalls, Incarnation: r.Incarnation, Begun: time.Now(),
			Status: v1alpha1.EndCallsStatus{EndCalls: s.EndCalls, Epoch: s.Epoch, Result: "InProgress"}}
		if s.Candidate {
			end.Status.Result, end.Status.Reason = "Refused", "Candidate"
		}
		end.Status.Time = end.Begun.UTC().Format(time.RFC3339)
		if r.Ends == nil {
			r.Ends = map[int32]End{}
		}
		r.Ends[s.SetID] = end
		if err := e.save(*r); err != nil {
			return err
		}
	}
	if end.Status.Result != "InProgress" || end.Incarnation != r.Incarnation {
		return nil
	}
	// A string, as the request may not fit Kamailio's 32-bit ints.
	return e.writeKey(ctx, "endc", fmt.Sprintf("%d:%s:%s", s.SetID, s.ClaimUID, s.Epoch), strconv.FormatInt(s.EndCalls, 10))
}

// endRound carries the End of set id one round on, from one closed read of
// the set in the End's incarnation. It cancels the INVITE of each call of
// the tuple not yet answered, ends by RPC each that stays unanswered or is
// answered, and leaves alone those that ended. It stops at the first RPC
// without an answer, and reports whether one had none. A restart repeats
// at most the RPCs of the round it cut short, which do no harm to a live
// dialog.
func (e *Executor) endRound(ctx context.Context, r *Record, id int32) (bool, error) {
	end := r.Ends[id]
	t := tuple{id, end.ClaimUID, end.Epoch}
	key := fmt.Sprintf("%d:%s:%s", id, t.claim, t.epoch)
	// The mark goes to the request's incarnation only.
	if tok, ok, err := e.get(ctx, "tok", "token"); err != nil || !ok || tok.Str != end.Incarnation {
		return noAnswer(err), err
	}
	if err := e.writeKey(ctx, "endc", key, strconv.FormatInt(end.EndCalls, 10)); err != nil {
		return noAnswer(err), err
	}
	dialogs, ok, err := e.endRead(ctx, t, end.Incarnation, end.Dialogs)
	if err != nil || !ok {
		return noAnswer(err), err
	}
	if end.Dialogs == nil {
		end.Dialogs = map[string]Ending{}
	}
	now := time.Now()
	var errs []error
	cut := false
	for _, k := range slices.Sorted(maps.Keys(dialogs)) {
		d := dialogs[k]
		p, st := end.Dialogs[k], member(d, "state").Int
		var ended *bool // what a dlg.end_dlg now would end
		var err error
		switch {
		case st == 5:
		case st <= 2 && p.Canceled.IsZero():
			// The transaction is gone, and so is the reason to cancel.
			_, err = e.ctl.Call(ctx, "tm.cancel", member(d, "call-id").Str, member(member(d, "caller"), "cseq").Str)
			if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == 400 && f.Message == "Transaction not found" {
				err = nil
			}
			if err == nil {
				p.Canceled = now
			}
			errs = append(errs, err)
		case st <= 2:
			if !p.Unanswered && now.Sub(p.Canceled) >= shortWait {
				ended = &p.Unanswered
			}
		case p.Answered.IsZero():
			p.Answered = now
			fallthrough
		default:
			wait := time.Duration(0)
			if st == 3 {
				wait = ackWait
			}
			if !p.Canceled.IsZero() {
				wait = max(wait, shortWait)
			}
			if !p.Ended && now.Sub(p.Answered) >= wait {
				ended = &p.Ended
			}
		}
		if ended != nil {
			// Fault 404: the dialog is gone.
			_, err = e.ctl.Call(ctx, "dlg.end_dlg", int(member(d, "h_entry").Int), int(member(d, "h_id").Int))
			err = unless(err, 404)
			*ended = err == nil
			errs = append(errs, err)
		}
		// A dialog that had ended before the request is none of its business.
		if p != (Ending{}) {
			p.CallID = member(d, "call-id").Str
			end.Dialogs[k] = p
		}
		// With no answer, Kamailio may have restarted, and the ids read
		// before may name other calls now.
		if noAnswer(err) {
			cut = true
			break
		}
	}
	if cut {
		r.Ends[id] = end
		return true, errors.Join(append(errs, e.save(*r))...)
	}
	for _, k := range slices.Sorted(maps.Keys(end.Dialogs)) {
		p := end.Dialogs[k]
		d, ok := dialogs[k]
		if p.Told || p.NotTold || !ended(p, d, ok) {
			continue
		}
		told, err := e.callerTold(ctx, p.CallID)
		if err != nil {
			errs = append(errs, err)
			break
		}
		p.Told, p.NotTold = told, !told
		end.Dialogs[k] = p
	}
	// What the checks read counts only under the token of the read.
	if tok, ok, err := e.get(ctx, "tok", "token"); err != nil || !ok || tok.Str != end.Incarnation {
		r.Ends[id] = end
		errs = append(errs, err)
		return noAnswer(errors.Join(errs...)), errors.Join(append(errs, e.save(*r))...)
	}
	old := end.Status
	up := settle(&end, dialogs, now)
	var unread error
	if end.Status.Result == "Done" {
		// Kamailio does not list the calls that a restart lost.
		var drained bool
		if drained, unread = e.relayDrained(ctx, t, end.Incarnation); unread != nil || !drained {
			end.Status.Result, end.Status.Reason = "InProgress", "RelayNotDrained"
		}
	}
	if !up && end.Status.Result != "InProgress" {
		// The route needs the mark no longer; fault 404 means it is gone.
		if _, err := e.ctl.Call(ctx, "htable.delete", "endc", key); unless(err, 404) != nil {
			end.Status.Result, end.Status.Reason = "InProgress", ""
			errs = append(errs, err)
		}
	}
	if end.Status != old {
		end.Status.Time = now.UTC().Format(time.RFC3339)
	}
	r.Ends[id] = end
	return noAnswer(errors.Join(errs...)), errors.Join(append(errs, unread, e.save(*r))...)
}

// relayDrained reports whether the relay of t has no call that Kamailio
// lost: Kamailio is still inc, the incarnation that registered the relay,
// or the relay drained or ended. Each RelayEpoch of t must say so.
func (e *Executor) relayDrained(ctx context.Context, t tuple, inc string) (bool, error) {
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	found := false
	for _, re := range l.Items {
		if t != (tuple{re.Spec.SetID, re.Spec.ClaimUID, re.Spec.Epoch}) {
			continue
		}
		found = true
		if re.Status.Kamailio.Token != inc && !slices.Contains([]string{"DrainComplete", "Ended"}, re.Status.Node.Phase) {
			return false, nil
		}
	}
	return found, nil
}

// EndCalls carries each end of calls in progress one round on, while its
// set's revision is acknowledged at the record's term, and reports each
// change in the set's status. It stops one whose set has another epoch
// now as Superseded, and one begun in another incarnation of Kamailio as
// Incomplete: the evidence of that one's calls is gone.
func (e *Executor) EndCalls(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.load()
	busy := false
	for _, end := range r.Ends {
		busy = busy || end.Status.Result == "InProgress"
	}
	// An idle tick calls nothing; reconcile reports a record it cannot load.
	if err != nil || !busy {
		return nil
	}
	if r, err = e.record(ctx); err != nil || r.Lost || r.TermBehind {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil || !r.at(ct) {
		return err
	}
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(r.Ends)) {
		end := r.Ends[id]
		if end.Status.Result != "InProgress" {
			continue
		}
		sa, err := e.kube.SetAuthorities.Get(ctx, v1alpha1.SetAuthorityName(id))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s, st := sa.Spec, sa.Status
		switch {
		case s.ClaimUID != end.ClaimUID || s.Epoch != end.Epoch:
			end.Status.Result, end.Status.Reason = "Superseded", "EpochChanged"
		case end.Incarnation != r.Incarnation:
			end.Status.Result, end.Status.Reason = "Incomplete", "KamailioRestart"
		case time.Since(end.Begun) >= endBound:
			// Also when no round read the set, or Apply never acknowledged
			// the request's revision.
			end.Status.Result, end.Status.Reason = "Incomplete", cmp.Or(end.Status.Reason, "TimedOut")
		case s.EndCalls != end.EndCalls || s.Term != r.Term || st.Term != s.Term || st.Revision != s.Revision ||
			st.Incarnation != r.Incarnation || st.ReadBack != "Matched":
			// Apply has the set's revision, or a newer request, to do first.
			continue
		default:
			lost, err := e.endRound(ctx, &r, id)
			errs = append(errs, err)
			// Kamailio may have restarted: the next set's round would
			// write the new incarnation.
			if lost {
				return errors.Join(errs...)
			}
			end = r.Ends[id]
		}
		if end.Status.Result != "InProgress" {
			end.Status.Time = time.Now().UTC().Format(time.RFC3339)
			r.Ends[id] = end
			if err := e.save(r); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if st.EndCalls != end.Status {
			sa.Status.EndCalls = end.Status
			_, err := e.kube.SetAuthorities.UpdateStatus(ctx, sa)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// endBound is how long an end of calls may take: the INVITE transaction of
// a call ended before an answer outlives its dialog by up to 64 s, and one
// revived then gets 4 s and a BYE transaction of up to 32 s, after the 8 s
// a callee may ignore the cancel; two rounds more.
const endBound = 110 * time.Second

// settle counts end's calls in dialogs, the tuple's read at now, gives the
// result and reports whether a call is up. Once each call it acted on has
// ended, none is up and each caller's side is checked, the result is Done,
// or Incomplete if a caller got a 2xx but no BYE; else Incomplete once
// endBound passed.
func settle(end *End, dialogs map[string]binrpc.Value, now time.Time) bool {
	st := &end.Status
	st.Reason = ""
	st.Ended, st.Accepted, st.Establishing, st.Established, st.Early = 0, 0, 0, 0, 0
	for _, d := range dialogs {
		switch member(d, "state").Int {
		case 1:
			st.Accepted++
		case 2, 3:
			st.Establishing++
		case 4:
			st.Established++
		}
	}
	st.CallerNotTold = 0
	unchecked := 0
	for k, p := range end.Dialogs {
		d, ok := dialogs[k]
		switch {
		case ended(p, d, ok):
			st.Ended++
			if p.NotTold {
				st.CallerNotTold++
			}
			if !p.Told && !p.NotTold {
				unchecked++
			}
		case member(d, "state").Int == 5:
			st.Early++
		}
	}
	up := st.Accepted+st.Establishing+st.Established+st.Early > 0
	switch {
	case up || unchecked > 0:
		if now.Sub(end.Begun) >= endBound {
			st.Result, st.Reason = "Incomplete", "TimedOut"
		}
	case st.CallerNotTold > 0:
		st.Result, st.Reason = "Incomplete", "CallerNotTold"
	default:
		st.Result = "Done"
	}
	return up
}

// ended reports whether the dialog of p, read as d if ok, has ended: it is
// gone, or in state 5 once answered. One ended before an answer has ended
// only once gone, as a 2xx can revive it until its INVITE transaction ends.
func ended(p Ending, d binrpc.Value, ok bool) bool {
	return !ok || member(d, "state").Int == 5 && !p.Answered.IsZero()
}

// callerTold reports whether the caller of call got no 2xx, or a BYE, or
// whether the call's end evidence is settled, from what the route keeps
// by the MD5 of the Call-ID.
func (e *Executor) callerTold(ctx context.Context, call string) (bool, error) {
	h := fmt.Sprintf("%x", md5.Sum([]byte(call)))
	tc, ok, err := e.get(ctx, "ans", h+":tc")
	if err != nil || !ok || tc.Kind != binrpc.Int || tc.Int != 1 {
		return err == nil, err
	}
	ep, ok, err := e.get(ctx, "evd", h+":ep")
	if err != nil || !ok || ep.Str == "s" {
		return err == nil, err
	}
	qc, ok, err := e.get(ctx, "evd", h+":qc")
	return ok && qc.Str != "", err
}

// endRead returns the dialogs of tuple t by h_entry:h_id, read once its
// set closed, or false: the set is not closed yet, or Kamailio's token is
// not inc after the read; the caller read it before. Kamailio lists no
// variables of a dialog in state 5, so those of known count by their id,
// which is not reused within an incarnation.
func (e *Executor) endRead(ctx context.Context, t tuple, inc string, known map[string]Ending) (map[string]binrpc.Value, bool, error) {
	closed, _, err := e.closedSets(ctx, []int32{t.set})
	if err != nil || len(closed) == 0 {
		return nil, false, err
	}
	all, err := e.dialogs(ctx)
	if err != nil {
		return nil, false, err
	}
	if tok, ok, err := e.get(ctx, "tok", "token"); err != nil || !ok || tok.Str != inc {
		return nil, false, err
	}
	dialogs := map[string]binrpc.Value{}
	for _, d := range all {
		k := fmt.Sprintf("%d:%d", member(d, "h_entry").Int, member(d, "h_id").Int)
		_, seen := known[k]
		if dt, ok := callTuple(d); ok && dt == t || seen && member(d, "state").Int == 5 {
			dialogs[k] = d
		}
	}
	return dialogs, true, nil
}

// noAnswer reports whether err holds an error other than Kamailio's fault,
// after which the RPC's outcome is unknown.
func noAnswer(err error) bool {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(j.Unwrap(), noAnswer)
	}
	_, fault := errors.AsType[*binrpc.Fault](err)
	return err != nil && !fault
}

// unless returns err, or nil for Kamailio's fault code.
func unless(err error, code int32) error {
	if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == code {
		return nil
	}
	return err
}
