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
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Fence commits the executor to its ControlTerm's term when that is newer,
// first in the record, then in the ControlTerm's fenceAck with Kamailio's
// lifecycle token. It writes a fenceAck of an older term or of another
// incarnation again, as a crash or a Kamailio restart leaves it. A
// ControlTerm behind the committed term keeps Kamailio closed, with no
// fenceAck. A record started anew waits for a term above its FenceAbove.
func (e *Executor) Fence(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.record(ctx)
	if err != nil {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	if err := e.checkTerm(ctx, &r, ct); err != nil {
		return err
	}
	// The status shows the leader which incarnation waits for its fence.
	if r.Term == 0 && ct.Spec.Term <= r.FenceAbove {
		if ct.Status.Incarnation != r.Incarnation {
			ct.Status.Incarnation = r.Incarnation
			if _, err := e.kube.ControlTerms.UpdateStatus(ctx, ct); err != nil {
				return err
			}
		}
		return fmt.Errorf("incarnation %s waits for a fence above term %d", r.Incarnation, r.FenceAbove)
	}
	raised := ct.Spec.Term > r.Term
	if raised || r.TermUID == "" {
		r.Term, r.TermUID, r.Acked = ct.Spec.Term, ct.UID, false
		if err := e.save(r); err != nil {
			return err
		}
	}
	if a := ct.Status.FenceAck; !raised && a.Term >= r.Term && a.Incarnation == r.Incarnation {
		return e.saveAcked(r)
	}
	if err := fault.Point(fault.ExecutorFenceBeforeAck); err != nil {
		return err
	}
	ct.Status.FenceAck = v1alpha1.FenceAck{Term: r.Term, Incarnation: r.Incarnation, Time: time.Now().UTC().Format(time.RFC3339)}
	ct.Status.Incarnation = r.Incarnation
	// The term is no longer behind, if a recovery ended that.
	ct.Status.CommittedTerm = 0
	if _, err := e.kube.ControlTerms.UpdateStatus(ctx, ct); err != nil {
		return err
	}
	if err := fault.Point(fault.ExecutorFenceAfterAck); err != nil {
		return err
	}
	return e.saveAcked(r)
}

// saveAcked records that the ControlTerm has the fenceAck of r's term. The
// executor knows it also if the save fails, and the next Fence saves it.
func (e *Executor) saveAcked(r Record) error {
	if r.Acked && e.acked == 0 {
		return nil
	}
	e.acked, e.ackedUID, r.Acked = r.Term, r.TermUID, true
	if err := e.save(r); err != nil {
		return err
	}
	e.acked, e.ackedUID = 0, ""
	return nil
}

// checkTerm keeps Kamailio closed to new calls once the ControlTerm is
// behind the committed term, as after a restore of the API from an old
// snapshot. The record keeps the state, and the ControlTerm's status shows
// the committed term for the administrator's recovery.
func (e *Executor) checkTerm(ctx context.Context, r *Record, ct *v1alpha1.ControlTerm) error {
	if !r.behind(ct) && !r.TermBehind && e.behind == nil {
		return nil
	}
	var err error
	if !r.TermBehind {
		if e.behind == nil {
			e.behind = ct
		}
		err = e.saveBehind(r)
	}
	why, now := fmt.Sprintf("the ControlTerm's term went below the committed %d", r.Term), "it"
	if r.TermUID != "" && ct.UID != r.TermUID {
		why, now = fmt.Sprintf("the ControlTerm is not the one of the committed term %d", r.Term), "its term"
	}
	// Reopen would open Kamailio for the mark.
	err = errors.Join(err, e.clearUnread(ctx))
	err = errors.Join(err, e.closeAdmission(ctx, fmt.Errorf("%s; %s is %d now", why, now, ct.Spec.Term), "TermBehind",
		why+"; new calls get 503 until an administrator recovers it; if it then stays Closed, restart Kamailio's container",
		why+" and auth_ready 0 is not confirmed; sets that are candidates may still admit new calls"))
	if ct.Status.CommittedTerm == r.Term {
		return err
	}
	// closeAdmission may have written the status.
	ct, gerr := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if gerr != nil {
		return errors.Join(err, gerr)
	}
	ct.Status.CommittedTerm = r.Term
	_, uerr := e.kube.ControlTerms.UpdateStatus(ctx, ct)
	return errors.Join(err, uerr)
}

// saveBehind saves in r that e.behind is behind it.
func (e *Executor) saveBehind(r *Record) error {
	r.TermBehind, r.BehindTerm, r.OldNonce = true, e.behind.Spec.Term, e.behind.Spec.Recovery.Nonce
	return e.save(*r)
}
