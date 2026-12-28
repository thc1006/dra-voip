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

package x04

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Handover is what worker-a's dra-voip-node recorded of a handover of
// Block from the relay of claim Old to that of claim New, in each of its
// processes of one boot. Unread says why Record may lack a process. When
// Waits is set, New must still wait for the quarantined Block at Until,
// and Holes says why New may not be the relay that waits.
type Handover struct {
	Record []events.Event `json:"-"`
	Unread string         `json:"-"`
	Block  string         `json:"block"`
	Old    string         `json:"old"`
	New    string         `json:"new"`
	Waits  bool           `json:"-"`
	Until  time.Time      `json:"-"`
	Holes  []string       `json:"-"`
}

// sinceCleaning reports whether the process that wrote block's first
// Cleaning in record still wrote an event at boottime at or later. The
// node runs one process at a time, so no other can have logged an event
// in between.
func sinceCleaning(record []events.Event, block string, at int64) bool {
	process := ""
	for _, e := range record {
		var d struct{ Block, To string }
		if process == "" && e.Kind == "block-state" && e.Boottime <= at && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.To == "Cleaning" {
			process = e.Process
		}
		if process != "" && e.Process == process && e.Boottime >= at {
			return true
		}
	}
	return false
}

// afterCleaning returns block's first state after its first Cleaning in
// record, when it went there, and when it was first Available after that
// Cleaning, all in boottime. What record does not show is "" or 0.
func afterCleaning(record []events.Event, block string) (next string, nextAt, available int64) {
	cleaned := false
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if cleaned && next == "" {
			next, nextAt = d.To, e.Boottime
		}
		if cleaned && d.To == "Available" {
			return next, nextAt, e.Boottime
		}
		cleaned = cleaned || d.To == "Cleaning"
	}
	return next, nextAt, 0
}

// endedBefore reports whether record has no event later than at. The node
// writes one every few seconds, so its log may have been cut. A stop would
// not do: the log of a process after it may be missing.
func endedBefore(record []events.Event, at time.Time) bool {
	return len(record) == 0 || !time.Unix(0, record[len(record)-1].Realtime).After(at)
}

// Order judges x04-order: New's first successful Prepare and its first
// AuthorizeStart OK each come after Block was first Available again after
// its first Cleaning, and the node never granted Block from a state other
// than Available. All are worker-a's CLOCK_BOOTTIME, so no clock offset
// enters. Each step is judged alone, on the part of the record that runs
// from each process's first event without a lost one, and up to the last
// event of a process that wrote no stop before the next; a step after that
// part, or not in the record, voids it. A record of two boots voids it,
// and so does one that may lack a process. A step too early fails it if
// tooEarly finds proof, and voids it otherwise. When New must still wait,
// any step that succeeded after one process logged Block go straight from
// Cleaning to Quarantined fails it. It is void if no process did, or if the
// record lost an event or has none later than Until.
func Order(h Handover) g1.Observation {
	fails, voids := badGrants(h.Record, h.Block), []string(nil)
	if h.Unread != "" {
		voids = append(voids, h.Unread)
	}
	var prepared, authorized int64
	for _, e := range h.Record {
		if e.BootID != h.Record[0].BootID {
			voids = append(voids, fmt.Sprintf("event %d of process %s is of boot %s, not %s", e.Seq, e.Process, e.BootID, h.Record[0].BootID))
			return g1.NewObservation("x04-order", fails, voids)
		}
		var d struct{ Claim, CDIID, Result string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "prepare-result" && d.Claim == h.New && d.CDIID != "" && prepared == 0:
			prepared = e.Boottime
		case e.Kind == "authorize-result" && d.Claim == h.New && d.Result == "OK" && authorized == 0:
			authorized = e.Boottime
		}
	}
	complete, lost := g1.Whole(h.Record)
	next, nextAt, available := afterCleaning(h.Record, h.Block)
	quarantined := h.Waits && next == "Quarantined" && nextAt <= complete && sinceCleaning(h.Record, h.Block, nextAt)
	if h.Waits {
		voids = append(voids, h.Holes...)
		if !quarantined {
			why := fmt.Sprintf("the record does not show %s go straight from Cleaning to Quarantined", h.Block)
			if next == "Quarantined" && nextAt <= complete {
				why += fmt.Sprintf(": the log of a process %s may be missing", beside(h.Record, nextAt))
			}
			voids = append(voids, why)
		}
		if endedBefore(h.Record, h.Until) {
			voids = append(voids, fmt.Sprintf("the record has no event later than %s, when the wait of claim %s ended", h.Until.Format(time.RFC3339Nano), h.New))
		}
	}
	early := func(at int64, what string) {
		f, v := tooEarly(h.Record, h.Block, h.Old, at, what)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	for _, step := range []struct {
		name string
		at   int64
	}{{"Prepare", prepared}, {"AuthorizeStart", authorized}} {
		switch {
		case step.at == 0 && h.Waits && lost == "":
		case step.at == 0 && h.Waits:
			voids = append(voids, fmt.Sprintf("the record may lack a %s of claim %s: %s", step.name, h.New, lost))
		case step.at == 0:
			voids = append(voids, fmt.Sprintf("the record has no %s of claim %s that succeeded", step.name, h.New))
		case quarantined && step.at > nextAt: // the cases below judge an earlier one
			fails = append(fails, fmt.Sprintf("%s of claim %s succeeded, and %s was Quarantined", step.name, h.New, h.Block))
		case step.at > complete:
			voids = append(voids, fmt.Sprintf("%s of claim %s came after %s", step.name, h.New, lost))
		case available == 0:
			early(step.at, fmt.Sprintf("%s of claim %s succeeded, and %s was never Available again", step.name, h.New, h.Block))
		case step.at <= available:
			early(step.at, fmt.Sprintf("%s of claim %s succeeded at boottime %d, before %s was Available again at %d", step.name, h.New, step.at, h.Block, available))
		}
	}
	return g1.NewObservation("x04-order", fails, voids)
}
