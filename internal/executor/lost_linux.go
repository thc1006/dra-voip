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

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// noKey is the fault of htable.get for a key that is not in the table.
const noKey = "Key name doesn't exist in htable."

// record loads the record. Once it finds the record lost while Kamailio's
// token remains, it keeps Kamailio closed to new calls instead, and
// returns the error that found the record lost.
func (e *Executor) record(ctx context.Context) (Record, error) {
	r, err := e.Load()
	if errors.Is(err, ErrRecordLost) && e.lost == nil {
		r, err = e.recordLost(ctx, err)
	}
	if e.lost != nil {
		return Record{}, e.closeAdmission(ctx, e.lost, "RecordLost",
			"the local record is lost; new calls get 503 until Kamailio restarts or an administrator recovers it",
			"the local record is lost and auth_ready 0 is not confirmed; sets that are candidates may still admit new calls")
	}
	return r, err
}

// recordLost handles a record found lost. While Kamailio's lifecycle token
// remains, Kamailio may hold an older leader's commands, so the executor
// enters the record loss state. Without a token Kamailio started empty, on
// a new install or after a restart: the executor starts a new record that
// commits to no term, so it applies nothing until the leader fences it.
func (e *Executor) recordLost(ctx context.Context, cause error) (Record, error) {
	_, err := e.ctl.Call(ctx, "htable.get", "tok", "token")
	if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == 500 && f.Message == noKey {
		return Record{}, e.Save(Record{})
	}
	if err != nil {
		return Record{}, fmt.Errorf("%w, and Kamailio's token is unknown: %w", cause, err)
	}
	e.lost = cause
	return Record{}, cause
}

// closeAdmission keeps Kamailio closed to new calls for cause, and says on
// the ControlTerm, with the closed or unconfirmed reason, and in a Warning
// Event of the given reason whether that is confirmed. It returns cause.
func (e *Executor) closeAdmission(ctx context.Context, cause error, event, closed, unconfirmed string) error {
	admission, reason := "Closed", closed
	gateErr := e.closeGate(ctx)
	if gateErr != nil {
		admission, reason = "ClosedUnconfirmed", unconfirmed
	}
	err := errors.Join(cause, gateErr)
	if reason == e.warned {
		return err
	}
	if reason != e.admission {
		if werr := e.writeAdmission(ctx, admission, reason); werr != nil {
			return errors.Join(err, werr)
		}
		e.admission = reason
	}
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

// closeGate sets auth_ready to 0, so that Kamailio answers initial
// INVITEs with 503, and reads it back.
func (e *Executor) closeGate(ctx context.Context) error {
	if _, err := e.ctl.Call(ctx, "pv.shvSet", "auth_ready", "int", 0); err != nil {
		return err
	}
	v, err := e.ctl.Call(ctx, "pv.shvGet", "auth_ready")
	if err != nil {
		return err
	}
	if len(v) != 1 {
		return fmt.Errorf("auth_ready reads %d values after it was set to 0", len(v))
	}
	// A missing member reads as the int 0, so its name is checked too.
	if got := member(v[0], "value"); got.Name != "value" || got.Kind != binrpc.Int || got.Int != 0 {
		return fmt.Errorf("auth_ready reads %+v after it was set to 0", v)
	}
	return nil
}
