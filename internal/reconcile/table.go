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

// Package reconcile compares the node's records with their
// EndpointOwnership objects and decides what to do about the difference.
package reconcile

import (
	"cmp"
	"slices"

	"github.com/thc1006/dra-voip/internal/ids"
)

// RelaxKind is the kind of a relaxation.
type RelaxKind int

const (
	Grant RelaxKind = iota + 1
	AuthorizeStart
	AddBlock
	CoolingToAvailable
	Init6 // first initialization, row 6
	Init7 // initialization after a transfer, row 7
)

var relaxNames = [...]string{"", "Grant", "AuthorizeStart", "AddBlock", "CoolingToAvailable", "Init6", "Init7"}

func (k RelaxKind) String() string { return relaxNames[k] }

// Intent is a relaxation intent that has not committed. BaseRV and
// Witness are set when the base is read.
type Intent struct {
	TxnID     ids.TxnID
	Kind      RelaxKind
	Init      bool
	Attempts  []ids.WriteID
	Abandoned bool
	TargetGen uint64
	Body      Body
	BaseRV    string
	Witness   ids.Nonce
	State     IntentState
}

// Owner is the part of a spec.owners entry the table reads.
type Owner struct {
	MachineUUID string
	Incarnation int64
}

// Scan is what the socket scan found on a record's ports. An incomplete
// scan is unknown, not empty.
type Scan int

const (
	ScanUnknown Scan = iota
	ScanEmpty
	ScanFound
)

// Local is the node's side of one record. HasRecord is false also when
// the only thing stored is an unfinished initialization intent.
// MachineUUID is this machine's, set with or without a record.
type Local struct {
	HasRecord, ArchiveMarker bool
	Scan                     Scan
	MachineUUID              string
	Incarnation              int64
	LocalGen, AckedGen       uint64
	OpenIntents              []Intent
	Abandoned                map[ids.TxnID]bool
	NonceSeen                func(ids.Nonce) bool
	WriteIDSeen              func(ids.WriteID) bool
}

// External is the EndpointOwnership as read. A zero ID was never written.
type External struct {
	Exists, RetiredIP bool
	Owners            []Owner
	Generation        uint64
	WriterIncarnation int64
	TxnID             ids.TxnID
	WriteID           ids.WriteID
	BootNonce         ids.Nonce
	UnackedConflicts  int
}

// NoConclusion is the Row of a round that decides nothing: without a
// local record or archive marker, rows 6 and 9 wait for a complete scan.
const NoConclusion = 0

// Decision is the row of the table that applies. Below row 4, also as Then,
// Under4 has the one of rows 5, 10, 11 and 13 that also applies. KeepInit
// says the intent of row 5 is an initialization; below row 4 it is the only
// kind completed, not abandoned. Row 11, and row 1 of a retired address, go
// on down the table to row Then.
type Decision struct {
	Row      int
	Under4   []int
	KeepInit bool
	Then     int
}

// Evaluate returns the first row of the reconcile table that matches.
func Evaluate(l Local, e External) Decision {
	// The CRD requires an owner; without one there is no O to compare.
	if !e.Exists || len(e.Owners) == 0 {
		return Decision{Row: 1}
	}
	if e.RetiredIP {
		e.RetiredIP = false
		d := Evaluate(l, e)
		return Decision{Row: 1, Under4: d.Under4, KeepInit: d.KeepInit, Then: cmp.Or(d.Then, d.Row)}
	}
	o := e.Owners[len(e.Owners)-1]
	switch {
	case l.HasRecord && o.Incarnation < l.Incarnation:
		return Decision{Row: 2}
	case o.MachineUUID != l.MachineUUID:
		return Decision{Row: 3}
	case !l.HasRecord && len(e.Owners) > 1 && e.WriterIncarnation < o.Incarnation && o.Incarnation < l.Incarnation:
		// An initialization after a later transfer is unfinished here.
		return Decision{Row: 2}
	case e.UnackedConflicts > 0:
		return under4(l, e)
	}
	if in, ok := written(l, e); ok {
		return Decision{Row: 5, KeepInit: in.Init}
	}
	older := !l.HasRecord || l.Incarnation < o.Incarnation
	switch {
	case !l.HasRecord && !l.ArchiveMarker && l.Scan == ScanEmpty && len(e.Owners) == 1 && e.Generation == 0:
		return Decision{Row: 6}
	case len(e.Owners) > 1 && e.WriterIncarnation < o.Incarnation && older:
		return Decision{Row: 7}
	case l.HasRecord && l.Incarnation == o.Incarnation && e.WriterIncarnation < o.Incarnation:
		return Decision{Row: 8}
	case older && e.WriterIncarnation == o.Incarnation,
		!l.HasRecord && (l.ArchiveMarker || l.Scan == ScanFound),
		// Only a transfer adds a newer owner, so one owner newer than the
		// record means the local state went back.
		l.HasRecord && l.Incarnation < o.Incarnation && len(e.Owners) == 1:
		return Decision{Row: 9}
	case !l.HasRecord && !l.ArchiveMarker && l.Scan == ScanUnknown:
		return Decision{Row: NoConclusion}
	case foreign(l, e):
		return Decision{Row: 10}
	case abandoned(l, e.TxnID):
		local, acked := max(l.LocalGen, e.Generation), max(l.AckedGen, e.Generation)
		return Decision{Row: 11, Then: generations(local, acked, e.Generation)}
	}
	return Decision{Row: generations(l.LocalGen, l.AckedGen, e.Generation)}
}

// under4 checks only rows 5, 10, 11 and 13.
func under4(l Local, e External) Decision {
	d := Decision{Row: 4}
	if in, ok := written(l, e); ok {
		d.Under4, d.KeepInit = []int{5}, in.Init
		return d
	}
	switch {
	case foreign(l, e):
		d.Under4 = []int{10}
	case abandoned(l, e.TxnID):
		// Raising localGen to the external generation rules out row 13.
		d.Under4 = []int{11}
	case e.Generation > l.LocalGen:
		d.Under4 = []int{13}
	}
	return d
}

// generations is row 12, 13 or 14.
func generations(local, acked, ext uint64) int {
	switch {
	case acked <= ext && ext <= local:
		return 12
	case ext > local:
		return 13
	}
	return 14
}

// foreign is row 10: a bootNonce or writeID the node did not write.
func foreign(l Local, e External) bool {
	return e.BootNonce != (ids.Nonce{}) && !seen(l.NonceSeen, e.BootNonce) ||
		e.WriteID != (ids.WriteID{}) && !seen(l.WriteIDSeen, e.WriteID)
}

// seen treats a missing history as empty.
func seen[T any](inHistory func(T) bool, v T) bool {
	return inHistory != nil && inHistory(v)
}

func abandoned(l Local, txn ids.TxnID) bool {
	return l.Abandoned[txn] || slices.ContainsFunc(l.OpenIntents, func(in Intent) bool {
		return in.TxnID == txn && in.Abandoned
	})
}

// written returns the open intent whose CAS the external record shows.
func written(l Local, e External) (Intent, bool) {
	for _, in := range l.OpenIntents {
		if in.TxnID == e.TxnID && !in.Abandoned && slices.Contains(in.Attempts, e.WriteID) {
			return in, true
		}
	}
	return Intent{}, false
}
