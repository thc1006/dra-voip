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
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ErrRetry marks an error after which the caller may try again later.
var ErrRetry = errors.New("try again later")

// ErrTable marks a record the reconcile table must settle first.
var ErrTable = errors.New("the record needs the reconcile table")

// Body is what a relaxation changes: the block, its next state, holder
// and epoch, and the caller an authorization is for.
type Body struct {
	Block, ToState   string
	ClaimUID, PodUID string
	Epoch            ids.EpochID
	CallerPID        uint32
	CallerStart      uint64 // clock ticks after boot
	CallerBootID     string
	Proto            uint8 // the relay protocol of an AuthorizeStart
}

// Holding is a block in state.db as a witness is compared with it: its
// state and latest epoch, and the claim that epoch was authorized for.
// RetiredClean says a Retired block retired after a clean end.
type Holding struct {
	State        string
	Epoch        ids.EpochID
	ClaimUID     string
	RetiredClean bool
}

// Change is one tightening of a block, kept until it is synced.
type Change struct {
	Block, ToState, ClaimUID, Reason string
}

// IntentState is how far the CAS of an intent got.
type IntentState int

const (
	Written   IntentState = iota // not sent
	Sent                         // sent, outcome unknown
	Confirmed                    // took effect, not committed here yet
)

// Tx is one local transaction on the record, under the local lock.
type Tx interface {
	Gens() (local, acked uint64, err error)
	SetGens(local, acked uint64) error
	// Intents returns every intent not yet committed, with its attempts.
	Intents() ([]Intent, error)
	// WriteIntent writes a new intent. The node's Ledger stores a grant's
	// files with it.
	WriteIntent(in Intent) error
	// ChangeIntent writes in over the intent of the same TxnID; its
	// attempts stay.
	ChangeIntent(in Intent) error
	DeleteIntent(txn ids.TxnID) error
	Abandon(txn ids.TxnID) error
	// NextWriteID takes the next writeID into the history.
	NextWriteID() (ids.WriteID, error)
	AddAttempt(txn ids.TxnID, w ids.WriteID) error
	AddSync(gen uint64, c Change) error
	DeleteSync(gen uint64) error
	WriteIDSeen(w ids.WriteID) (bool, error)
	// Holdings returns the record's blocks by name.
	Holdings() (map[string]Holding, error)
}

// Ledger is the record in state.db.
type Ledger interface {
	// Update runs f in one local transaction, rolled back if f fails.
	Update(f func(Tx) error) error
}

// ExternalStore reads and writes EndpointOwnerships on the API server.
type ExternalStore interface {
	// Get is a quorum read. It returns the Date of the response.
	Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error)
	// UpdateStatus writes eo's status if the record is still at rv.
	UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership, rv string) (*v1alpha1.EndpointOwnership, error)
	// Watch sends the record name, or every record if name is empty, each
	// time it changes after rv.
	Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error)
}
