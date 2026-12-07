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
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Config is what a Reconciler works on: one record and this boot.
type Config struct {
	Name          string // of the EndpointOwnership
	MachineUUID   string
	Incarnation   int64
	BootNonce     ids.Nonce
	WitnessSource string
	External      ExternalStore
	Ledger        Ledger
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

// checkBase returns an ErrTable error unless eo, as read for a status
// write, allows this relaxation. Initializations compare only their own
// condition: generation 0, or a writerIncarnation below the owner's.
func (r *Reconciler) checkBase(tx Tx, kind RelaxKind, eo *v1alpha1.EndpointOwnership) error {
	st := eo.Status
	switch kind {
	case Init6:
		if st.Generation != 0 {
			return fmt.Errorf("%w: generation %d, not 0", ErrTable, st.Generation)
		}
		return nil
	case Init7:
		if len(eo.Spec.Owners) == 0 || st.WriterIncarnation >= eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation {
			return fmt.Errorf("%w: no owner, or written by incarnation %d already", ErrTable, st.WriterIncarnation)
		}
		return nil
	}
	return r.checkWritten(tx, eo)
}

// checkWritten is checkBase for a record already written: it must be this
// machine's and boot's, at ackedGen, last written by this node and
// without unacked conflicts.
func (r *Reconciler) checkWritten(tx Tx, eo *v1alpha1.EndpointOwnership) error {
	st := eo.Status
	if len(eo.Spec.Owners) == 0 {
		return fmt.Errorf("%w: no owner", ErrTable)
	}
	o := eo.Spec.Owners[len(eo.Spec.Owners)-1]
	_, acked, err := tx.Gens()
	if err != nil {
		return err
	}
	w, werr := ids.ParseWriteID(st.WriteID)
	seen, err := tx.WriteIDSeen(w)
	switch {
	case err != nil:
		return err
	case o.MachineUUID != r.MachineUUID || o.Incarnation != r.Incarnation:
		return fmt.Errorf("%w: owner %s incarnation %d", ErrTable, o.MachineUUID, o.Incarnation)
	case st.BootNonce != r.BootNonce.String():
		return fmt.Errorf("%w: bootNonce %q is not this boot's", ErrTable, st.BootNonce)
	case st.Generation < 0 || uint64(st.Generation) != acked:
		return fmt.Errorf("%w: generation %d, ackedGen %d", ErrTable, st.Generation, acked)
	case werr != nil || !seen:
		return fmt.Errorf("%w: writeID %q is not this node's", ErrTable, st.WriteID)
	case int64(len(st.Conflicts)) > eo.Spec.ConflictAck:
		return fmt.Errorf("%w: unacked conflicts", ErrTable)
	}
	return nil
}

// openIntent returns the intent of txn; ok is false once it is gone or
// abandoned.
func openIntent(tx Tx, txn ids.TxnID) (in Intent, ok bool, err error) {
	open, err := tx.Intents()
	if err != nil {
		return Intent{}, false, err
	}
	i := slices.IndexFunc(open, func(in Intent) bool { return in.TxnID == txn })
	if i < 0 || open[i].Abandoned {
		return Intent{}, false, nil
	}
	return open[i], true, nil
}
