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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RetryCAS settles an intent whose CAS has an unknown outcome. It took
// effect if the record shows its txnID and one of its writeIDs, and it
// never will once the record moved past its base under another txnID.
// Otherwise the CAS goes out again, on the same base and witness. One that
// took effect on a record that fails CheckOwner is abandoned, unless it is
// an initialization's (design L431).
func (r *Reconciler) RetryCAS(ctx context.Context, txn ids.TxnID) (Intent, error) {
	ctx, unlock, err := r.lock(ctx, "RetryCAS")
	if err != nil {
		return Intent{}, err
	}
	defer unlock()
	return r.retry(ctx, txn)
}

// retry is RetryCAS under the external lock.
func (r *Reconciler) retry(ctx context.Context, txn ids.TxnID) (Intent, error) {
	var in Intent
	err := r.Ledger.Update(func(tx Tx) error {
		var ok bool
		var err error
		in, ok, err = openIntent(tx, txn)
		if !ok || in.State != Sent {
			return cmp.Or(err, fmt.Errorf("intent %v has no CAS of unknown outcome", txn))
		}
		return nil
	})
	if err != nil {
		return in, err
	}
	gctx, cancel := r.within(context.WithoutCancel(ctx), TAPI)
	eo, _, err := r.External.Get(gctx, r.Name)
	cancel()
	if err != nil {
		return in, fmt.Errorf("%w: %w: %w", ErrRetry, ErrUnknown, err)
	}
	if eo.Status.TxnID == txn.String() {
		if !Shows(eo, in) {
			return in, fmt.Errorf("%w: txnID %v with writeID %q of no attempt", ErrTable, txn, eo.Status.WriteID)
		}
		if err := r.CheckOwner(eo); err != nil && !in.Init {
			return in, errors.Join(fmt.Errorf("%w: %w", ErrRetry, err), r.abandon(txn))
		}
		return r.confirm(in)
	}
	if eo.ResourceVersion != in.BaseRV {
		if err := r.abandon(txn); err != nil {
			return in, err
		}
		return in, fmt.Errorf("%w: intent %v can no longer take effect", ErrRetry, txn)
	}
	return r.cas(context.WithoutCancel(ctx), in, eo)
}

// Shows reports whether eo shows a CAS of in: its txnID with one of its
// writeIDs.
func Shows(eo *v1alpha1.EndpointOwnership, in Intent) bool {
	w, err := ids.ParseWriteID(eo.Status.WriteID)
	return err == nil && eo.Status.TxnID == in.TxnID.String() && slices.Contains(in.Attempts, w)
}
