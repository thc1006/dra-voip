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

package gatefault

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

func TestTombstoned(t *testing.T) {
	rec := func(kind journal.Kind, call, id string) journal.Record {
		return journal.Record{Kind: kind, CallID: call, ID: id}
	}
	set, clear, seal := rec(journal.TombstoneSet, "x1", "o1"), rec(journal.TombstoneClear, "x1", ""), journal.Record{Kind: journal.Seal}
	offer, unknown := rec(journal.Request, "x1", "o1"), rec(journal.Unknown, "x1", "o1")
	good := []journal.Record{offer, unknown, set, clear, seal}
	at := func(s float64) time.Time {
		return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).Add(time.Duration(s * float64(time.Second)))
	}
	release := func(s float64) []HoldEvent { return []HoldEvent{{At: at(s), What: "released deletes"}} }
	del := func(s float64) []ngstream.Direction {
		return []ngstream.Direction{{Messages: []ngstream.Message{{At: at(s), Value: map[string]any{"command": "delete", "call-id": "x1"}}}}}
	}
	for _, tc := range []struct {
		name         string
		journal      []journal.Record
		hold         []HoldEvent
		backend      []ngstream.Direction
		held         bool
		lost         error
		want, reason string
	}{
		{"cleared, then sealed", good, release(16), del(16.1), true, nil, "holds", ""},
		{"sealed first", []journal.Record{set, seal, clear}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"sealed, another call cleared", []journal.Record{set, rec(journal.TombstoneClear, "y1", ""), seal}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"set again", []journal.Record{set, clear, set, seal}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"sealed first, not held nor released", []journal.Record{set, seal}, nil, nil, false, nil, "fail", "sealed with x1's tombstone open"},
		{"never cleared nor sealed", []journal.Record{set}, release(16), nil, true, nil, "void", "was not cleared"},
		{"no tombstone after an unknown offer", []journal.Record{offer, unknown, seal}, release(16), nil, true, nil, "fail", "whose first offer had an unknown outcome"},
		{"no tombstone nor seal", []journal.Record{offer, unknown}, release(16), nil, true, nil, "void", "no tombstone of x1"},
		{"only a delete unknown", []journal.Record{offer, rec(journal.Request, "x1", "d1"), rec(journal.Unknown, "x1", "d1"), seal}, release(16), nil, true, nil, "void", "no tombstone of x1"},
		{"released before the close", good, release(9), nil, true, nil, "void", "did not close before"},
		{"not released", good, nil, nil, true, nil, "void", "did not close before"},
		{"drained before the release", good, release(62), nil, true, nil, "fail", "drain ended at 12:01:01, before"},
		{"drained early, no hits", good, release(62), nil, false, nil, "fail", "drain ended at 12:01:01, before"},
		{"drained early, no hits nor tombstone", good[:1], release(62), nil, false, nil, "void", "no tombstone of x1"},
		{"drained early, no hits, a packet lost", good, release(62), nil, false, errors.New("1 dropped"), "holds", ""},
		{"drained early after a delete", good, release(62), del(60), true, nil, "void", "sent x1's delete at 12:01:00"},
	} {
		l := Late{Closed: Closed{At: at(10)}, Drained: at(61), Journal: tc.journal, Hold: tc.hold, Backend: tc.backend, BackendErr: tc.lost}
		fails, voids := Tombstoned("x1", "released deletes", l, tc.held)
		o := g1.NewObservation("tombstone", fails, voids)
		if string(o.Result) != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, o.Result, o.Reasons, tc.want, tc.reason)
		}
	}
}
