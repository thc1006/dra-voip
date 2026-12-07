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
