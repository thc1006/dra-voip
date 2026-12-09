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

package reconcile

import (
	"context"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
)

// heartbeat writes a new writeID, and nothing else, to the record, so that
// a copy of this machine that is idle still finds its writeID gone (row
// 10). It writes, under the external lock and at the resourceVersion it
// read, only a record checkWritten accepts, with no intent open and no
// tightening left to sync.
func (r *Reconciler) heartbeat(ctx context.Context) error {
	ctx, unlock, err := locks.Acquire(ctx, locks.External, r.ext, 0)
	if err != nil {
		return err
	}
	defer unlock()
	hctx, cancel := r.within(ctx, 2*TAPI)
	defer cancel()
	eo, _, err := r.External.Get(hctx, r.Name)
	if err != nil {
		return fmt.Errorf("%w: heartbeat: %w", ErrRetry, err)
	}
	var w ids.WriteID
	err = r.Ledger.Update(func(tx Tx) error {
		local, acked, err := tx.Gens()
		if err != nil {
			return err
		}
		intents, err := tx.Intents()
		switch {
		case err != nil:
			return err
		case local != acked || slices.ContainsFunc(intents, func(in Intent) bool { return !in.Abandoned }):
			return fmt.Errorf("%w: heartbeat: a tightening or an intent is open", ErrRetry)
		}
		if err := r.checkWritten(tx, eo); err != nil {
			return err
		}
		w, err = tx.NextWriteID()
		return err
	})
	if err != nil {
		return err
	}
	rv := eo.ResourceVersion
	eo.Status.WriteID = w.String()
	if _, err := r.External.UpdateStatus(hctx, eo, rv); err != nil {
		return fmt.Errorf("%w: heartbeat: %w", ErrRetry, err)
	}
	return fault.Point(fault.HeartbeatAfterCAS)
}
