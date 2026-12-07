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
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

const (
	thisMachine  = "0f6d3c2a-8b1e-4d5f-9a7c-2e4b6d8f0a1c"
	otherMachine = "7a9c1e3f-5b7d-4f1a-8c3e-5a7c9e1b3d5f"
)

// normal is a node whose record matches the external one: generation 5,
// incarnation 2 after one transfer, nothing pending.
func normal() (Local, External) {
	l := Local{
		HasRecord:   true,
		MachineUUID: thisMachine,
		Incarnation: 2,
		LocalGen:    5,
		AckedGen:    5,
		Abandoned:   map[ids.TxnID]bool{},
		NonceSeen:   func(ids.Nonce) bool { return true },
		WriteIDSeen: func(ids.WriteID) bool { return true },
	}
	e := External{
		Exists:            true,
		Owners:            []Owner{{MachineUUID: thisMachine, Incarnation: 1}, {MachineUUID: thisMachine, Incarnation: 2}},
		Generation:        5,
		WriterIncarnation: 2,
		TxnID:             ids.TxnID{1},
		WriteID:           ids.WriteID{7: 9, 8: 1},
		BootNonce:         ids.Nonce{1},
	}
	return l, e
}

type rowCase struct {
	name string
	edit func(*Local, *External)
	want int
}

func checkRows(t *testing.T, cases []rowCase) {
	t.Helper()
	for _, c := range cases {
		l, e := normal()
		c.edit(&l, &e)
		if got := Evaluate(l, e); got.Row != c.want {
			t.Errorf("%s: row %d, want %d (%+v)", c.name, got.Row, c.want, got)
		}
	}
}

// checkNotRows checks that no case lands on its row.
func checkNotRows(t *testing.T, cases []rowCase) {
	t.Helper()
	for _, c := range cases {
		l, e := normal()
		c.edit(&l, &e)
		if got := Evaluate(l, e); got.Row == c.want {
			t.Errorf("%s: row %d", c.name, got.Row)
		}
	}
}

func TestRows1To4(t *testing.T) {
	checkRows(t, []rowCase{
		{"record missing", func(l *Local, e *External) { e.Exists = false }, 1},
		{"IP retired", func(l *Local, e *External) { e.RetiredIP = true }, 1},
		{"no owner", func(l *Local, e *External) { e.Owners = nil }, 1},
		{"owner incarnation below local", func(l *Local, e *External) { l.Incarnation = 3 }, 2},
		{"owner on another machine", func(l *Local, e *External) { e.Owners[1].MachineUUID = otherMachine }, 3},
		{"unacknowledged conflict", func(l *Local, e *External) { e.UnackedConflicts = 1 }, 4},

		{"rows 1 and 3", func(l *Local, e *External) {
			e.Exists = false
			e.Owners[1].MachineUUID = otherMachine
		}, 1},
		{"rows 2 and 3", func(l *Local, e *External) {
			l.Incarnation = 3
			e.Owners[1].MachineUUID = otherMachine
		}, 2},
		{"rows 3 and 4", func(l *Local, e *External) {
			e.Owners[1].MachineUUID = otherMachine
			e.UnackedConflicts = 2
		}, 3},
	})

	// Without a local record there is no local incarnation to compare.
	l, e := normal()
	l.HasRecord, l.Incarnation = false, 3
	if got := Evaluate(l, e); got.Row == 2 {
		t.Errorf("row 2 without a local record")
	}
}

// fresh is a node seen for the first time: no local record, one owner and
// an external record nobody wrote.
func fresh(l *Local, e *External) {
	l.HasRecord, l.Incarnation, l.LocalGen, l.AckedGen = false, 0, 0, 0
	l.Scan = ScanEmpty
	e.Owners = e.Owners[1:]
	e.Generation, e.WriterIncarnation = 0, 0
	e.TxnID, e.WriteID, e.BootNonce = ids.TxnID{}, ids.WriteID{}, ids.Nonce{}
}

func TestRows5To7(t *testing.T) {
	sent := func(l *Local, e *External) {
		l.OpenIntents = []Intent{
			{TxnID: ids.TxnID{2}, Kind: Grant, Attempts: []ids.WriteID{e.WriteID}},
			{TxnID: e.TxnID, Kind: AuthorizeStart, Attempts: []ids.WriteID{{8: 3}, e.WriteID}},
		}
	}
	checkRows(t, []rowCase{
		{"own intent written", sent, 5},
		{"own initialization written", func(l *Local, e *External) {
			fresh(l, e)
			e.Generation, e.WriterIncarnation = 1, 2
			e.TxnID, e.WriteID = ids.TxnID{3}, ids.WriteID{8: 4}
			l.OpenIntents = []Intent{{TxnID: e.TxnID, Kind: Init6, Init: true, Attempts: []ids.WriteID{e.WriteID}}}
		}, 5},
		{"first time", fresh, 6},
		{"after a transfer, before the first start", func(l *Local, e *External) {
			fresh(l, e)
			e.Owners = []Owner{{MachineUUID: otherMachine, Incarnation: 1}, {MachineUUID: thisMachine, Incarnation: 2}}
		}, 7},
		{"after a transfer, no local record", func(l *Local, e *External) {
			l.HasRecord = false
			e.WriterIncarnation = 1
		}, 7},
		{"after a transfer, older local record", func(l *Local, e *External) {
			l.Incarnation = 1
			e.WriterIncarnation = 1
		}, 7},
		{"rows 4 and 5", func(l *Local, e *External) {
			sent(l, e)
			e.UnackedConflicts = 1
		}, 4},
	})

	checkNotRows(t, []rowCase{
		{"txnID matches, writeID of no attempt", func(l *Local, e *External) {
			sent(l, e)
			l.OpenIntents[1].Attempts = l.OpenIntents[1].Attempts[:1]
		}, 5},
		{"intent abandoned", func(l *Local, e *External) {
			sent(l, e)
			l.OpenIntents[1].Abandoned = true
		}, 5},
		{"sockets found", func(l *Local, e *External) {
			fresh(l, e)
			l.Scan = ScanFound
		}, 6},
		{"scan incomplete", func(l *Local, e *External) {
			fresh(l, e)
			l.Scan = ScanUnknown
		}, 6},
		{"archive marker", func(l *Local, e *External) {
			fresh(l, e)
			l.ArchiveMarker = true
		}, 6},
		{"generation written", func(l *Local, e *External) {
			fresh(l, e)
			e.Generation = 1
		}, 6},
		{"local record of the owner's incarnation", func(l *Local, e *External) {
			e.WriterIncarnation = 1
		}, 7},
		{"one owner", func(l *Local, e *External) {
			l.HasRecord = false
			e.Owners = e.Owners[1:]
			e.WriterIncarnation = 1
		}, 7},
	})
}

func TestRows8To11(t *testing.T) {
	// A writeID is in the history when both its sequence number and its
	// random half are. normal writes sequence 9.
	history := func(l *Local, _ *External) {
		h := map[uint64][8]byte{8: {7}, 9: {1}}
		l.WriteIDSeen = func(w ids.WriteID) bool {
			r, ok := h[w.Seq()]
			return ok && r == [8]byte(w[8:])
		}
	}
	checkRows(t, []rowCase{
		{"external not initialized by the owner", func(l *Local, e *External) { e.WriterIncarnation = 1 }, 8},
		{"no local record, owner initialized", func(l *Local, e *External) { l.HasRecord = false }, 9},
		{"older local record, owner initialized", func(l *Local, e *External) { l.Incarnation = 1 }, 9},
		{"no local record, sockets found", func(l *Local, e *External) {
			fresh(l, e)
			l.Scan = ScanFound
		}, 9},
		{"no local record, archive marker", func(l *Local, e *External) {
			fresh(l, e)
			l.ArchiveMarker = true
		}, 9},
		{"no local record, archive marker, scan incomplete", func(l *Local, e *External) {
			fresh(l, e)
			l.ArchiveMarker, l.Scan = true, ScanUnknown
		}, 9},
		{"no local record, scan incomplete", func(l *Local, e *External) {
			fresh(l, e)
			l.Scan = ScanUnknown
		}, NoConclusion},
		{"no local record, scan incomplete, bootNonce not ours", func(l *Local, e *External) {
			fresh(l, e)
			l.Scan = ScanUnknown
			e.BootNonce = ids.Nonce{9}
			l.NonceSeen = func(ids.Nonce) bool { return false }
		}, NoConclusion},
		{"bootNonce not ours", func(l *Local, e *External) { l.NonceSeen = func(ids.Nonce) bool { return false } }, 10},
		{"no bootNonce history", func(l *Local, e *External) { l.NonceSeen = nil }, 10},
		{"writeID sequence known, random half not", func(l *Local, e *External) {
			history(l, e)
			e.WriteID[8] = 2
		}, 10},
		{"writeID sequence beyond the history", func(l *Local, e *External) {
			history(l, e)
			e.WriteID[7] = 10
		}, 10},
		{"late CAS of an abandoned intent", func(l *Local, e *External) { l.Abandoned[e.TxnID] = true }, 11},
		{"late CAS of an intent marked abandoned", func(l *Local, e *External) {
			l.OpenIntents = []Intent{{TxnID: e.TxnID, Kind: Grant, Attempts: []ids.WriteID{e.WriteID}, Abandoned: true}}
		}, 11},

		{"rows 8 and 10", func(l *Local, e *External) {
			e.WriterIncarnation = 1
			l.NonceSeen = func(ids.Nonce) bool { return false }
		}, 8},
		{"rows 9 and 10", func(l *Local, e *External) {
			l.HasRecord = false
			l.NonceSeen = func(ids.Nonce) bool { return false }
		}, 9},
		{"rows 10 and 11", func(l *Local, e *External) {
			l.Abandoned[e.TxnID] = true
			l.WriteIDSeen = func(ids.WriteID) bool { return false }
		}, 10},
	})

	checkNotRows(t, []rowCase{
		// Writing back would hand an older incarnation's generations to
		// the newer owner.
		{"one owner newer than the local record, status never written", func(l *Local, e *External) {
			e.Owners = []Owner{{MachineUUID: thisMachine, Incarnation: 3}}
			e.Generation, e.WriterIncarnation = 0, 0
			e.TxnID, e.WriteID, e.BootNonce = ids.TxnID{}, ids.WriteID{}, ids.Nonce{}
		}, 8},
		{"writeID in the history", history, 10},
		{"no bootNonce written", func(l *Local, e *External) {
			e.BootNonce = ids.Nonce{}
			l.NonceSeen = func(ids.Nonce) bool { return false }
		}, 10},
		{"no writeID written", func(l *Local, e *External) {
			e.WriteID = ids.WriteID{}
			l.WriteIDSeen = func(ids.WriteID) bool { return false }
		}, 10},
	})
}
