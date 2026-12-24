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
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Fence commits the executor to its ControlTerm's term when that is newer,
// first in the record, then in the ControlTerm's fenceAck with Kamailio's
// lifecycle token. It writes a fenceAck of an older term or of another
// incarnation again, as a crash or a Kamailio restart leaves it. A term
// below the committed one keeps Kamailio closed, with no fenceAck. A
// record started anew waits for a term above its FenceAbove.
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
	switch {
	case ct.Spec.Term > r.Term:
		r.Term = ct.Spec.Term
		if err := e.save(r); err != nil {
			return err
		}
	case ct.Status.FenceAck.Term >= r.Term && ct.Status.FenceAck.Incarnation == r.Incarnation:
		return nil
	}
	if err := fault.Point(fault.ExecutorFenceBeforeAck); err != nil {
		return err
	}
	ct.Status.FenceAck = v1alpha1.FenceAck{Term: r.Term, Incarnation: r.Incarnation, Time: time.Now().UTC().Format(time.RFC3339)}
	ct.Status.Incarnation = r.Incarnation
	// The term is no longer behind, if a recovery ended that.
	ct.Status.CommittedTerm = 0
	_, err = e.kube.ControlTerms.UpdateStatus(ctx, ct)
	return err
}

// checkTerm keeps Kamailio closed to new calls once the ControlTerm's term
// went below the committed one, as after a restore of the API from an old
// snapshot: a term of that number may be another leader's. The record
// keeps the state, and the ControlTerm's status shows the committed term
// for the administrator's recovery, which alone ends it.
func (e *Executor) checkTerm(ctx context.Context, r *Record, ct *v1alpha1.ControlTerm) error {
	if ct.Spec.Term >= r.Term && !r.TermBehind {
		return nil
	}
	if !r.TermBehind {
		r.TermBehind, r.BehindTerm = true, ct.Spec.Term
		if err := e.save(*r); err != nil {
			return err
		}
	}
	if ct.Status.CommittedTerm != r.Term {
		ct.Status.CommittedTerm = r.Term
		if _, err := e.kube.ControlTerms.UpdateStatus(ctx, ct); err != nil {
			return err
		}
	}
	why := fmt.Sprintf("the ControlTerm's term went below the committed %d", r.Term)
	return e.closeAdmission(ctx, fmt.Errorf("%s; it is %d now", why, ct.Spec.Term), "TermBehind",
		why+"; new calls get 503 until an administrator recovers it",
		why+" and auth_ready 0 is not confirmed; sets that are candidates may still admit new calls")
}
