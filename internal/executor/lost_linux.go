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
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// noKey is the fault of htable.get for a key that is not in the table.
const noKey = "Key name doesn't exist in htable."

// record loads the record of the Kamailio incarnation whose token Kamailio
// holds. Without a token Kamailio started empty, on a new install or after
// a restart, so the record starts a new incarnation, and a lost record is
// started anew: it commits to no term until the leader fences this
// incarnation with a term above the one it reads now. Once it finds the
// record lost, or not the one of the token, while Kamailio holds a token,
// it keeps Kamailio closed to new calls instead, marks the record lost at
// the ControlTerm's term, and returns the error that found it.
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
		if err == nil && r.Lost {
			err = fmt.Errorf("%w at term %d", ErrRecordLost, r.LostTerm)
		}
		if errors.Is(err, ErrRecordLost) && inc == "" {
			var ct *v1alpha1.ControlTerm
			if ct, err = e.kube.ControlTerms.Get(ctx, e.kube.Term); err == nil {
				r, e.behind = Record{FenceAbove: ct.Spec.Term, Unmarked: r.Unmarked}, nil
			}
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
		var markErr error
		if !r.Lost {
			r, markErr = e.markLost(ctx)
		}
		cause = errors.Join(err, markErr)
		if markErr == nil {
			e.lost, e.lostTerm, e.lostUID, e.lostNonce = err, r.LostTerm, r.TermUID, r.OldNonce
		}
	}
	return Record{}, e.closeAdmission(ctx, cause, "RecordLost",
		"the local record is lost; new calls get 503 until Kamailio restarts or an administrator recovers it",
		"the local record is lost and auth_ready 0 is not confirmed; sets that are candidates may still admit new calls")
}

// markLost replaces the record by one that says it is lost at the
// ControlTerm's term, so that a restarted executor knows that term too,
// with the relays of counted, and returns it. When the save fails, the next
// try writes the same.
func (e *Executor) markLost(ctx context.Context) (Record, error) {
	if e.foundLost == nil {
		ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
		if err != nil {
			return Record{}, err
		}
		e.foundLost = ct
	}
	ct := e.foundLost
	relays, err := e.counted(ctx)
	if err != nil {
		return Record{}, err
	}
	r := Record{TermUID: ct.UID, Lost: true, LostTerm: ct.Spec.Term, OldNonce: ct.Spec.Recovery.Nonce, Unmarked: relays}
	// Kamailio closed when the ControlTerm was found behind, not now.
	if e.behind != nil {
		r.OldNonce = e.behind.Spec.Recovery.Nonce
	}
	return r, e.save(r)
}

// counted returns the relays that Kamailio has evidence counters of. A set
// gets them before it is a candidate.
func (e *Executor) counted(ctx context.Context) ([]string, error) {
	evo, err := e.dump(ctx, "evo")
	var relays []string
	for _, k := range slices.Sorted(maps.Keys(evo)) {
		if t, ok := parseTuple(strings.Split(k, ":")); ok {
			relays = append(relays, relayOf(v1alpha1.SetAuthoritySpec{ClaimUID: t.claim, Epoch: t.epoch}))
		}
	}
	return relays, err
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
