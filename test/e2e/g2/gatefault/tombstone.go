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
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
)

// Tombstoned returns why l fails or is void as a run in which call's first
// offer had an unknown outcome: the gate set a tombstone, no delete of call
// reached RTPengine before the event freed of hold.log, which was after
// admission closed, and neither the journal's seal nor the end of the drain
// came before the tombstone was cleared. held says that the gate's own
// delete and Kamailio's were held until freed, which a whole backend.pcap
// without one shows too: else the one that was not may have ended the drain
// early.
func Tombstoned(call, freed string, l Late, held bool) (fails, voids []string) {
	var set, open, unknown, sealed bool
	var first string // the ID of call's first offer
	for _, r := range l.Journal {
		if sealed = r.Kind == journal.Seal; sealed {
			break
		}
		if r.CallID != call {
			continue
		}
		switch r.Kind {
		case journal.Request:
			if first == "" {
				first = r.ID
			}
		case journal.Unknown:
			unknown = unknown || r.ID == first
		case journal.TombstoneSet:
			set, open = true, true
		case journal.TombstoneClear:
			open = false
		}
	}
	switch {
	case sealed && open:
		fails = append(fails, "the journal was sealed with "+call+"'s tombstone open")
	case sealed && unknown && !set:
		fails = append(fails, "the journal has no tombstone of "+call+", whose first offer had an unknown outcome")
	case !set:
		voids = append(voids, "the journal has no tombstone of "+call)
	case open:
		voids = append(voids, call+"'s tombstone was not cleared")
	}
	release, ok := At(l.Hold, freed)
	if !ok || l.Closed.At.IsZero() || !l.Closed.At.Before(release) {
		return fails, append(voids, "admission did not close before the driver released the deletes")
	}
	held = held || set && l.BackendErr == nil
	for _, d := range l.Backend {
		for _, m := range d.Messages {
			if m.Value["command"] == "delete" && m.Value["call-id"] == call && m.At.Before(release) {
				held = false
				voids = append(voids, fmt.Sprintf("the gate sent %s's delete at %s, before the driver released it", call, m.At.UTC().Format(time.TimeOnly)))
			}
		}
	}
	if held && !l.Drained.IsZero() && l.Drained.Before(release) {
		fails = append(fails, fmt.Sprintf("the drain ended at %s, before the driver released the deletes", l.Drained.UTC().Format(time.TimeOnly)))
	}
	return fails, voids
}
