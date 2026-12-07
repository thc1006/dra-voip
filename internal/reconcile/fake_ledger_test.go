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
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/thc1006/dra-voip/internal/ids"
)

// fakeLedger is one record in memory. A transaction works on a copy that
// replaces the record only when f returns nil.
type fakeLedger struct {
	mu  sync.Mutex
	rec fakeRecord
	// failConfirm fails the write of a Confirmed intent.
	failConfirm bool
}

type fakeRecord struct {
	local, acked uint64
	intents      []Intent
	files        map[ids.TxnID]GrantFiles
	writeIDs     []ids.WriteID
	syncs        map[uint64]Change
}

func (l *fakeLedger) Update(f func(Tx) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx := &fakeTx{rec: l.rec, failConfirm: l.failConfirm}
	tx.rec.intents = slices.Clone(l.rec.intents)
	tx.rec.files = maps.Clone(l.rec.files)
	tx.rec.writeIDs = slices.Clone(l.rec.writeIDs)
	tx.rec.syncs = maps.Clone(l.rec.syncs)
	if err := f(tx); err != nil {
		return err
	}
	l.rec = tx.rec
	return nil
}

// record returns a copy of the record as committed.
func (l *fakeLedger) record() fakeRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.rec
	r.intents = slices.Clone(r.intents)
	return r
}

type fakeTx struct {
	rec         fakeRecord
	failConfirm bool
}

func (t *fakeTx) Gens() (uint64, uint64, error) { return t.rec.local, t.rec.acked, nil }

func (t *fakeTx) SetGens(local, acked uint64) error {
	t.rec.local, t.rec.acked = local, acked
	return nil
}

func (t *fakeTx) Intents() ([]Intent, error) { return slices.Clone(t.rec.intents), nil }

// WriteIntent refuses a grant without its files, as state.db does.
func (t *fakeTx) WriteIntent(in Intent, f GrantFiles) error {
	if slices.ContainsFunc(t.rec.intents, func(o Intent) bool { return o.TxnID == in.TxnID }) {
		return errors.New("txnID in use")
	}
	if (in.Kind == Grant) != (len(f.Endpoint) > 0 && len(f.CDI) > 0) {
		return errors.New("only a grant has files, and it has both")
	}
	if in.Kind == Grant {
		if t.rec.files == nil {
			t.rec.files = map[ids.TxnID]GrantFiles{}
		}
		t.rec.files[in.TxnID] = f
	}
	in.Abandoned = false
	t.rec.intents = append(t.rec.intents, in)
	return nil
}

func (t *fakeTx) WriteIDSeen(w ids.WriteID) (bool, error) {
	return slices.Contains(t.rec.writeIDs, w), nil
}

func (t *fakeTx) ChangeIntent(in Intent) error {
	i := t.index(in.TxnID)
	if i < 0 || t.failConfirm && in.State == Confirmed {
		return errors.New("no such intent, or disk full")
	}
	in.Attempts, in.Abandoned = t.rec.intents[i].Attempts, t.rec.intents[i].Abandoned
	t.rec.intents[i] = in
	return nil
}

func (t *fakeTx) index(txn ids.TxnID) int {
	return slices.IndexFunc(t.rec.intents, func(in Intent) bool { return in.TxnID == txn })
}

func (t *fakeTx) DeleteIntent(txn ids.TxnID) error {
	t.rec.intents = slices.DeleteFunc(t.rec.intents, func(in Intent) bool { return in.TxnID == txn })
	return nil
}

func (t *fakeTx) Abandon(txn ids.TxnID) error {
	if i := t.index(txn); i >= 0 {
		t.rec.intents[i].Abandoned = true
	}
	return nil
}

// NextWriteID numbers the writeIDs from 1 in the order they are taken.
func (t *fakeTx) NextWriteID() (ids.WriteID, error) {
	var w ids.WriteID
	binary.BigEndian.PutUint64(w[:8], uint64(len(t.rec.writeIDs)+1))
	rand.Read(w[8:])
	t.rec.writeIDs = append(t.rec.writeIDs, w)
	return w, nil
}

func (t *fakeTx) AddAttempt(txn ids.TxnID, w ids.WriteID) error {
	i := t.index(txn)
	if i < 0 {
		return errors.New("no such intent")
	}
	t.rec.intents[i].Attempts = append(slices.Clip(t.rec.intents[i].Attempts), w)
	return nil
}

func (t *fakeTx) AddSync(gen uint64, c Change) error {
	if t.rec.syncs == nil {
		t.rec.syncs = map[uint64]Change{}
	}
	t.rec.syncs[gen] = c
	return nil
}

func (t *fakeTx) DeleteSync(gen uint64) error {
	delete(t.rec.syncs, gen)
	return nil
}
