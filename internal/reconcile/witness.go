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
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Witness sources, the values of --witness-source.
const (
	SourceKamailio = "kamailio"
	SourceNone     = "none"
)

var errReplaced = errors.New("witness request replaced")

// witness writes a witness request with nonce n and waits for the answer,
// step 2. A request replaced meanwhile is written again, once.
func (r *Reconciler) witness(ctx context.Context, kind RelaxKind, n ids.Nonce) (v1alpha1.Witness, error) {
	for range 2 {
		eo, _, err := r.External.Get(ctx, r.Name)
		if err != nil {
			return v1alpha1.Witness{}, fmt.Errorf("%w: witness request: %w", ErrRetry, err)
		}
		if err := r.Ledger.Update(func(tx Tx) error { return r.checkBase(tx, kind, eo) }); err != nil {
			return v1alpha1.Witness{}, err
		}
		rv := eo.ResourceVersion
		eo.Status.WitnessRequest = v1alpha1.WitnessRequest{Nonce: n.String(), SetIDs: setIDs(eo)}
		eo, err = r.External.UpdateStatus(ctx, eo, rv)
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return v1alpha1.Witness{}, fmt.Errorf("%w: witness request: %w", ErrRetry, err)
		}
		w, err := r.await(ctx, n, eo.ResourceVersion)
		if !errors.Is(err, errReplaced) {
			return w, err
		}
	}
	return v1alpha1.Witness{}, fmt.Errorf("%w: witness request replaced twice", ErrRetry)
}

// await watches the record from rv until it carries a witness for n of
// this node's source.
func (r *Reconciler) await(ctx context.Context, n ids.Nonce, rv string) (v1alpha1.Witness, error) {
	ch, err := r.External.Watch(ctx, r.Name, rv)
	if err != nil {
		return v1alpha1.Witness{}, fmt.Errorf("%w: watch: %w", ErrRetry, err)
	}
	for {
		var eo *v1alpha1.EndpointOwnership
		var ok bool
		select {
		case <-ctx.Done():
			return v1alpha1.Witness{}, fmt.Errorf("%w: no witness: %w", ErrRetry, ctx.Err())
		case eo, ok = <-ch:
		}
		if !ok {
			return v1alpha1.Witness{}, fmt.Errorf("%w: watch ended", ErrRetry)
		}
		if eo.Status.WitnessRequest.Nonce != n.String() {
			return v1alpha1.Witness{}, errReplaced
		}
		// A witness of another source is no witness.
		w := eo.Status.Witness
		if w.Nonce != n.String() || w.Source != r.WitnessSource {
			continue
		}
		if len(w.Counts) > 0 || w.Unattributed > 0 {
			return w, fmt.Errorf("%w: the witness shows dialogs", ErrRetry)
		}
		return w, nil
	}
}

// setIDs returns the record's Kamailio sets, each once.
func setIDs(eo *v1alpha1.EndpointOwnership) []int64 {
	var s []int64
	for _, b := range eo.Spec.Blocks {
		s = append(s, int64(b.KamailioSetID))
	}
	slices.Sort(s)
	return slices.Compact(s)
}
