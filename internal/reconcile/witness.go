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
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// WitnessAge is how old a witness may be at the Date of the base read.
const WitnessAge = 5 * time.Second

// ClockMargin is how far a writer's clock may be behind: what WitnessAge leaves after Ww and the Date's second.
const ClockMargin = WitnessAge - Ww - time.Second

var errReplaced = errors.New("witness request replaced")

// toBase runs steps 1 to 3 of a relaxation: the intent, a witness unless
// the record is initialized after a transfer, and the base for the CAS.
// It returns the intent as stored and the base.
func (r *Reconciler) toBase(ctx context.Context, kind RelaxKind, body Body) (Intent, *v1alpha1.EndpointOwnership, error) {
	in, err := r.begin(kind, body)
	if err != nil {
		return in, nil, err
	}
	var w v1alpha1.Witness
	if kind != Init7 {
		rand.Read(in.Witness[:])
		if w, err = r.witness(ctx, kind, body.Block, in.Witness); err != nil {
			return in, nil, err
		}
		if kind == Grant {
			if err := fault.Point(fault.PrepareAfterWitness); err != nil {
				return in, nil, err
			}
		}
	}
	eo, at, err := r.External.Get(ctx, r.Name)
	if err != nil {
		return in, nil, fmt.Errorf("%w: base: %w", ErrRetry, err)
	}
	if kind != Init7 {
		if err := witnessFresh(w, at); err != nil {
			return in, nil, err
		}
	}
	in.BaseRV = eo.ResourceVersion
	err = r.Ledger.Update(func(tx Tx) error {
		if err := r.checkBase(tx, kind, eo); err != nil {
			return err
		}
		// A tightening may have abandoned it meanwhile.
		if _, ok, err := openIntent(tx, in.TxnID); !ok {
			return cmp.Or(err, fmt.Errorf("%w: intent %v was abandoned", ErrRetry, in.TxnID))
		}
		return tx.ChangeIntent(in)
	})
	if err == nil && kind == Grant {
		err = fault.Point(fault.PrepareAfterBaseRead)
	}
	return in, eo, err
}

// witness writes a witness request with nonce n and waits for the answer,
// step 2, which it judges for a relaxation on block target. A request
// replaced meanwhile is written again, once.
func (r *Reconciler) witness(ctx context.Context, kind RelaxKind, target string, n ids.Nonce) (v1alpha1.Witness, error) {
	for range 2 {
		eo, _, err := r.External.Get(ctx, r.Name)
		if err != nil {
			return v1alpha1.Witness{}, fmt.Errorf("%w: witness request: %w", ErrRetry, err)
		}
		var held map[string]Holding
		err = r.Ledger.Update(func(tx Tx) error {
			if err := r.checkBase(tx, kind, eo); err != nil {
				return err
			}
			held, err = tx.Holdings()
			return err
		})
		if err != nil {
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
		if errors.Is(err, errReplaced) {
			continue
		}
		if err == nil {
			err = r.judge(ctx, kind, target, w, eo.Spec.Blocks, held)
		}
		return w, err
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
		// Only the token shows that the read stayed in one Kamailio lifetime.
		if w.Source == v1alpha1.WitnessSourceKamailio && w.KamailioToken == "" {
			return w, fmt.Errorf("%w: the witness has no Kamailio token", ErrRetry)
		}
		return w, checkCounts(w.Counts)
	}
}

// checkCounts returns ErrRetry for counts that cannot be judged: two rows
// of one (set, claim, epoch), or a row whose dialogs are not the sum of
// its states, as from a controller older than them.
func checkCounts(counts []v1alpha1.WitnessCount) error {
	seen := map[v1alpha1.WitnessCount]bool{}
	for _, c := range counts {
		if c.Dialogs != c.Accepted+c.Establishing+c.Established {
			return fmt.Errorf("%w: the witness counts %d dialogs on set %d without their states", ErrRetry, c.Dialogs, c.SetID)
		}
		k := v1alpha1.WitnessCount{SetID: c.SetID, ClaimUID: c.ClaimUID, Epoch: c.Epoch}
		if seen[k] {
			return fmt.Errorf("%w: the witness counts set %d, claim %s, epoch %s twice", ErrRetry, c.SetID, c.ClaimUID, c.Epoch)
		}
		seen[k] = true
	}
	return nil
}

// UnstoredQuarantine is a block to quarantine that state.db does not hold
// yet, the target of AddBlock; the caller stores it Quarantined.
type UnstoredQuarantine struct{ Block, Reason string }

func (e *UnstoredQuarantine) Error() string {
	return fmt.Sprintf("block %s, not stored yet, goes to Quarantined for %s", e.Block, e.Reason)
}

// holdingStates are the states of a block that its latest epoch holds.
var holdingStates = []string{"Starting", "Serving", "Draining", "Cleaning"}

// judge compares witness w of a relaxation of kind on block target with
// the record's blocks and those held in state.db when the request was
// written (design L483 to L485). A block with a dialog that its epoch
// does not hold goes to Quarantined for WitnessMismatch, and target with
// any dialog for WitnessDialog; a target that state.db does not hold yet,
// as AddBlock's, comes back as an UnstoredQuarantine.
// A dialog holds the relaxation back when it is on target, on a set of
// no single block in state.db, not attributed, or anywhere in an
// initialization's witness. With a Kamailio witness, so does a set the
// record gives to two blocks, retired ones included: a set's dialogs
// belong to its one block. So does target's set, or any set of an
// initialization, that the read did not close, and a counter fault.
func (r *Reconciler) judge(ctx context.Context, kind RelaxKind, target string, w v1alpha1.Witness, blocks []v1alpha1.BlockEntry, held map[string]Holding) error {
	bySet := map[int32][]string{}
	for _, b := range blocks {
		bySet[b.KamailioSetID] = append(bySet[b.KamailioSetID], b.Name)
	}
	for _, set := range slices.Sorted(maps.Keys(bySet)) {
		if names := bySet[set]; len(names) > 1 && r.WitnessSource == v1alpha1.WitnessSourceKamailio {
			r.Log.Warn("the record gives one Kamailio set to two blocks", "record", r.Name, "set", set, "blocks", names)
			return fmt.Errorf("%w: blocks %s share Kamailio set %d", ErrRetry, strings.Join(names, ", "), set)
		}
	}
	var unheld []string
	quarantine := map[string]string{} // the reason, by block
	if w.Unattributed > 0 {
		unheld = append(unheld, fmt.Sprintf("%d not attributed", w.Unattributed))
	}
	// Only a closed set has exact counts. A counter fault closes none, so
	// it holds back even a target the record does not list.
	kamailio := r.WitnessSource == v1alpha1.WitnessSourceKamailio
	fault := kamailio && w.CounterFault
	var open []int32
	for _, b := range blocks {
		if kamailio && (kind == Init6 || b.Name == target) && !slices.Contains(w.ClosedSetIDs, b.KamailioSetID) {
			open = append(open, b.KamailioSetID)
		}
	}
	onTarget := false
	for _, c := range w.Counts {
		var block string
		if names := bySet[c.SetID]; len(names) == 1 {
			block = names[0]
		}
		h, local := held[block]
		n := c.Accepted + c.Establishing + c.Established + c.TerminalOutstanding
		switch {
		case n == 0:
		case kind == Init6:
			unheld = append(unheld, fmt.Sprintf("%d on set %d", n, c.SetID))
		// The target of AddBlock is not in state.db yet.
		case block == target:
			onTarget = true
			quarantine[block] = "WitnessDialog"
		case !local:
			unheld = append(unheld, fmt.Sprintf("%d on set %d", n, c.SetID))
		case !slices.Contains(holdingStates, h.State) || h.Epoch.String() != c.Epoch || h.ClaimUID != c.ClaimUID:
			quarantine[block] = "WitnessMismatch"
		}
	}
	var errs []error
	for _, b := range slices.Sorted(maps.Keys(quarantine)) {
		// A retired block keeps its state, and no block is on its ports
		// while every retirement is unclean (design L483).
		h, local := held[b]
		switch {
		case !local:
			errs = append(errs, &UnstoredQuarantine{Block: b, Reason: quarantine[b]})
		case h.State != "Quarantined" && h.State != "Retired":
			errs = append(errs, r.Quarantine(ctx, b, h.State, quarantine[b]))
		}
	}
	if len(unheld) > 0 {
		r.Log.Warn("the witness shows dialogs that no block of this node holds", "record", r.Name, "dialogs", unheld)
	}
	if len(open) > 0 || fault {
		r.Log.Warn("the witness did not close the Kamailio sets to relax", "record", r.Name, "sets", open, "counterFault", w.CounterFault)
	}
	switch {
	case onTarget:
		errs = append(errs, fmt.Errorf("the witness shows dialogs on block %s", target))
	case len(unheld) > 0:
		errs = append(errs, fmt.Errorf("the witness shows dialogs %s", strings.Join(unheld, ", ")))
	case len(open) > 0 || fault:
		errs = append(errs, fmt.Errorf("the witness did not close Kamailio sets %v, counter fault %v", open, w.CounterFault))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrRetry, err)
	}
	return nil
}

// setIDs returns the record's Kamailio sets, each once.
func setIDs(eo *v1alpha1.EndpointOwnership) []int32 {
	var s []int32
	for _, b := range eo.Spec.Blocks {
		s = append(s, b.KamailioSetID)
	}
	slices.Sort(s)
	return slices.Compact(s)
}

// witnessFresh checks the witness against the Date of the base read, which
// is up to a second behind the response.
func witnessFresh(w v1alpha1.Witness, date time.Time) error {
	read, err := time.Parse(time.RFC3339Nano, w.ReadTime)
	upper := date.Add(time.Second)
	switch {
	case err != nil:
		return fmt.Errorf("%w: witness readTime: %w", ErrRetry, err)
	case read.After(upper):
		return fmt.Errorf("%w: witness read at %v, %v after the base read at %v", ErrRetry, read, read.Sub(date), date)
	case upper.Sub(read) > WitnessAge:
		return fmt.Errorf("%w: witness read at %v is stale at %v, the end of the Date's second, %v after it", ErrRetry, read, upper, upper.Sub(read))
	}
	return nil
}
