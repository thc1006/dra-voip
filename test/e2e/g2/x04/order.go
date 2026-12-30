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
	"cmp"
	"encoding/json"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Handover is what worker-a's dra-voip-node recorded of a handover of
// Block from the relay of claim Old to that of claim New, in each of its
// processes of one boot. Unread says why Record may lack a process, or
// that Old or its epoch is not known. When Waits is set, New must still
// wait for the quarantined Block at Until, and Holes says why New may not
// be the relay that waits.
type Handover struct {
	Record   []events.Event `json:"-"`
	Unread   string         `json:"-"`
	Block    string         `json:"block"`
	Old      string         `json:"old"`
	OldEpoch string         `json:"oldEpoch"`
	New      string         `json:"new"`
	Waits    bool           `json:"-"`
	Until    time.Time      `json:"-"`
	Holes    []string       `json:"-"`
}

// turnOf returns the events of record after holder's last successful
// Prepare, in which block leaves holder: before it the block may have gone
// through Cleaning for another claim. With no such Prepare it returns all
// of record and, if that has more than one Cleaning, says why the first
// may be another claim's.
func turnOf(record []events.Event, block, holder string) (turn []events.Event, doubt string) {
	held, cleaned := 0, 0
	for i, e := range record {
		var d struct{ Block, To, Claim, CDIID string }
		switch {
		case json.Unmarshal(e.Data, &d) != nil:
		case e.Kind == "prepare-result" && d.Claim == holder && d.CDIID != "":
			held = i + 1
		case e.Kind == "block-state" && d.Block == block && d.To == "Cleaning":
			cleaned++
		}
	}
	if held == 0 && cleaned > 1 {
		doubt = fmt.Sprintf("%s went to Cleaning %d times, and the record has no Prepare of claim %s to tell which was its", block, cleaned, holder)
	}
	return record[held:], doubt
}

// unlogged returns why turn may lack a state of block, or "": one that it
// has did not start from the last one before it in the same boot, as when
// the log of a process in between is missing.
func unlogged(turn []events.Event, block string) string {
	var last, boot string
	for _, e := range turn {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if e.BootID == boot && d.From != "" && d.From != last {
			return fmt.Sprintf("the record may lack a state of %s before event %d of process %s, or a whole log: it went from %s, and was last %s", block, e.Seq, e.Process, d.From, last)
		}
		last, boot = d.To, e.BootID
	}
	return ""
}

// lastOfCleaner returns the last event of the process that logged block's
// first Cleaning in record. The node runs one process at a time, so up to
// then no other can have logged an event.
func lastOfCleaner(record []events.Event, block string) (last events.Event) {
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Process == last.Process ||
			last.Process == "" && e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.To == "Cleaning" {
			last = e
		}
	}
	return last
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

// Order judges x04-order: each successful Prepare and AuthorizeStart of
// New comes after Block was first Available again after its first Cleaning
// since Old's last successful Prepare, and the node never granted Block
// from a state other than Available. All are worker-a's CLOCK_BOOTTIME, so
// no clock offset enters. Each step is judged alone, on the part of the
// record that runs from each process's first event without a lost one, and
// up to the last event of a process that wrote no stop before the next;
// the first of its kind after that part, or none in the record, voids it.
// A record of two boots voids it, and so does one that may lack a process
// or for which turnOf or unlogged has a doubt. A step too early fails it if
// tooEarly finds proof, and voids it otherwise.
// When New must still wait, any step that succeeded after one process
// logged Block go straight from Cleaning to Quarantined fails it. It is
// void if no process did, if that one has no event later than Until, or if
// the record lost an event.
func Order(h Handover) g1.Observation {
	fails, voids := badGrants(h.Record, h.Block), []string(nil)
	if h.Unread != "" {
		voids = append(voids, h.Unread)
	}
	type step struct {
		name string
		at   int64
	}
	var steps []step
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
		case e.Kind == "prepare-result" && d.Claim == h.New && d.CDIID != "":
			steps = append(steps, step{"Prepare", e.Boottime})
		case e.Kind == "authorize-result" && d.Claim == h.New && d.Result == "OK":
			steps = append(steps, step{"AuthorizeStart", e.Boottime})
		}
	}
	complete, lost := g1.Whole(h.Record)
	turn, doubt := turnOf(h.Record, h.Block, h.Old)
	if doubt = cmp.Or(doubt, unlogged(turn, h.Block)); doubt != "" {
		voids = append(voids, doubt)
	}
	next, nextAt, available := afterCleaning(turn, h.Block)
	last := lastOfCleaner(turn, h.Block)
	quarantined := h.Waits && next == "Quarantined" && nextAt <= complete && last.Boottime >= nextAt
	if h.Waits {
		voids = append(voids, h.Holes...)
		if !quarantined {
			why := fmt.Sprintf("the record does not show %s go straight from Cleaning to Quarantined", h.Block)
			if next == "Quarantined" && nextAt <= complete {
				why += fmt.Sprintf(": the log of a process %s may be missing", beside(h.Record, nextAt))
			}
			voids = append(voids, why)
		}
		if !time.Unix(0, last.Realtime).After(h.Until) {
			voids = append(voids, fmt.Sprintf("the process that logged Cleaning has no event later than %s, when the wait of claim %s ended", h.Until.Format(time.RFC3339Nano), h.New))
		}
	}
	early := func(at int64, what string) {
		f, v := tooEarly(h.Record, h.Block, h.Old, at, what)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	seen := map[string]bool{}
	for _, s := range steps {
		again := seen[s.name]
		seen[s.name] = true
		switch {
		case quarantined && s.at > nextAt: // the cases below judge an earlier one
			fails = append(fails, fmt.Sprintf("%s of claim %s succeeded, and %s was Quarantined", s.name, h.New, h.Block))
		case s.at > complete && again: // the first tells
		case s.at > complete:
			voids = append(voids, fmt.Sprintf("%s of claim %s came after %s", s.name, h.New, lost))
		case available == 0:
			early(s.at, fmt.Sprintf("%s of claim %s succeeded, and %s was never Available again", s.name, h.New, h.Block))
		case s.at <= available:
			early(s.at, fmt.Sprintf("%s of claim %s succeeded at boottime %d, before %s was Available again at %d", s.name, h.New, s.at, h.Block, available))
		}
	}
	for _, name := range []string{"Prepare", "AuthorizeStart"} {
		switch {
		case seen[name] || h.Waits && lost == "":
		case h.Waits:
			voids = append(voids, fmt.Sprintf("the record may lack a %s of claim %s: %s", name, h.New, lost))
		default:
			voids = append(voids, fmt.Sprintf("the record has no %s of claim %s that succeeded", name, h.New))
		}
	}
	return g1.NewObservation("x04-order", fails, voids)
}
