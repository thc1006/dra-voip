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
	"crypto/rand"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/fault"
)

// Config is what a Reconciler works on: one record and this boot.
type Config struct {
	Ledger Ledger
}

// Reconciler runs the relaxations of one record.
type Reconciler struct {
	Config
}

// New returns a Reconciler for c.
func New(c Config) *Reconciler { return &Reconciler{Config: c} }

// begin writes the intent of a relaxation, step 1, under a new txnID and
// the next generation, with a grant's files. It refuses while a
// tightening waits for its sync or another intent is open.
func (r *Reconciler) begin(kind RelaxKind, body Body, files GrantFiles) (Intent, error) {
	in := Intent{Kind: kind, Init: kind == Init6 || kind == Init7, Body: body}
	rand.Read(in.TxnID[:])
	err := r.Ledger.Update(func(tx Tx) error {
		local, acked, err := tx.Gens()
		if err != nil {
			return err
		}
		if local != acked {
			return fmt.Errorf("%w: generation %d is not synced", ErrRetry, local)
		}
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(open, func(in Intent) bool { return !in.Abandoned }); i >= 0 {
			return fmt.Errorf("%w: intent %v is open", ErrRetry, open[i].TxnID)
		}
		in.TargetGen = local + 1
		if err := tx.SetGens(in.TargetGen, acked); err != nil {
			return err
		}
		return tx.WriteIntent(in, files)
	})
	if err != nil {
		return Intent{}, err
	}
	switch kind {
	case Grant:
		err = fault.Point(fault.PrepareAfterIntent)
	case AuthorizeStart:
		err = fault.Point(fault.AuthorizeAfterIntent)
	}
	return in, err
}
