//go:build linux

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

package g1

import (
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// Rebooted is what the Cooling check saw of a block whose node rebooted
// while it cooled: the node's boot IDs before and after, its event
// record across both, the block in state.db right before the reboot and
// in the new boot once dra-voip-node registered, and when table inet
// dravoip was loaded again in the new boot, in its CLOCK_BOOTTIME ns.
type Rebooted struct {
	Block         string
	Boots         [2]string
	Record        []events.Event
	Before, After state.BlockRecord
	Table         int64
}

// CoolingBootPrecondition judges cooling-boot-precondition: the boot
// changed while the block cooled without a holder, from a counter base
// above 0, which the new boot's counter starts below.
func CoolingBootPrecondition(c Rebooted) Observation {
	o := check{kind: "cooling-boot-precondition"}
	if c.Boots[0] == "" || c.Boots[1] == "" || c.Boots[0] == c.Boots[1] {
		o.voidf("precondition", "the boot ID was %q, then %q: no reboot shown", c.Boots[0], c.Boots[1])
	}
	if b := c.Before; b.State != "Cooling" || b.ClaimUID != "" || b.CoolingBase == 0 {
		o.voidf("precondition", "before the reboot %s was %s, held by %q, with a counter base of %d", c.Block, b.State, b.ClaimUID, b.CoolingBase)
	}
	if e, to, ok := leftCooling(inBoot(c.Record, c.Boots[0]), c.Block); ok {
		o.voidf("precondition", "%s left Cooling for %s in event %d, before the reboot", c.Block, to, e.Seq)
	}
	return o.done()
}

// CoolingBootBase judges cooling-boot-base: in the new boot the block
// cools from a counter base of 0, since a time in that boot no earlier
// than dra-voip-node's first event there (design L721).
func CoolingBootBase(c Rebooted) Observation {
	o := check{kind: "cooling-boot-base"}
	first, ok := bootStart(c.Record, c.Boots[1])
	switch a := c.After; {
	case !ok:
		o.voidf("observation-requirement", "the record of boot %s is not of one dra-voip-node process from event 1", c.Boots[1])
	case a.State != "Cooling":
		o.voidf("observation-requirement", "state.db of boot %s holds %s %s, not Cooling", c.Boots[1], c.Block, a.State)
	case a.StateBootID != c.Boots[1] || a.CoolingBase != 0 || a.StateBoottime < first.Boottime:
		o.fail("%s cools from a base of %d since %d ns of boot %s, want 0 since boot %s's first event at %d ns or later",
			c.Block, a.CoolingBase, a.StateBoottime, a.StateBootID, c.Boots[1], first.Boottime)
	}
	return o.done()
}

// CoolingBootTimer judges cooling-boot-timer: in the new boot the block
// cools for node.CoolingTime again before it is Available, counted from
// dra-voip-node's first event there, the earliest it sees the new boot
// (design L721).
func CoolingBootTimer(c Rebooted) Observation {
	o := check{kind: "cooling-boot-timer"}
	first, ok := bootStart(c.Record, c.Boots[1])
	if !ok {
		o.voidf("observation-requirement", "the record of boot %s is not of one dra-voip-node process from event 1", c.Boots[1])
		return o.done()
	}
	if e, to, ok := leftCooling(inBoot(c.Record, c.Boots[1]), c.Block); ok && to == "Available" {
		if d := time.Duration(e.Boottime - first.Boottime); d < node.CoolingTime {
			o.fail("%s was Available %v after the first event of boot %s, before a cooling time of %v", c.Block, d, c.Boots[1], node.CoolingTime)
		}
	}
	return o.done()
}

// CoolingBootNoTable judges cooling-boot-no-table: the block does not
// leave Cooling in the new boot before table inet dravoip is loaded again
// (design L721). It is void unless the table stayed away for a cooling
// time and two rounds after dra-voip-node registered.
func CoolingBootNoTable(c Rebooted) Observation {
	o := check{kind: "cooling-boot-no-table"}
	record := inBoot(c.Record, c.Boots[1])
	i := slices.IndexFunc(record, func(e events.Event) bool { return e.Kind == "register" })
	switch {
	case i < 0:
		o.voidf("observation-requirement", "no register event in boot %s", c.Boots[1])
	case time.Duration(c.Table-record[i].Boottime) < node.CoolingTime+2*reconcile.Period:
		o.voidf("precondition", "the table was loaded %v after the register event of boot %s", time.Duration(c.Table-record[i].Boottime), c.Boots[1])
	}
	if e, to, ok := leftCooling(record, c.Block); ok && e.Boottime < c.Table {
		o.fail("%s left Cooling for %s at %d ns of boot %s, before the table was loaded at %d ns", c.Block, to, e.Boottime, c.Boots[1], c.Table)
	}
	return o.done()
}

// wentOn reports whether the record of boot has no gap and goes on for a
// cooling time and two rounds after the table was loaded, at boottime
// table, and after sent, if not zero: a block that still cools then did
// not leave.
func wentOn(record []events.Event, boot string, table int64, sent time.Time) bool {
	record = inBoot(record, boot)
	if complete, _ := Whole(record); complete != math.MaxInt64 || table == 0 {
		return false
	}
	const limit = node.CoolingTime + 2*reconcile.Period
	last := record[len(record)-1]
	return time.Duration(last.Boottime-table) >= limit && (sent.IsZero() || time.Unix(0, last.Realtime).Sub(sent) >= limit)
}

// leftCooling returns the first event in record that moves block out of
// Cooling, and the state it moves it to.
func leftCooling(record []events.Event, block string) (events.Event, string, bool) {
	for _, e := range record {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.From == "Cooling" {
			return e, d.To, true
		}
	}
	return events.Event{}, "", false
}

// bootStart returns the first event in boot, if the record there is of
// one process from event 1.
func bootStart(record []events.Event, boot string) (events.Event, bool) {
	procs := byProcess(inBoot(record, boot))
	if len(procs) != 1 || procs[0][0].Seq != 1 {
		return events.Event{}, false
	}
	return procs[0][0], true
}
