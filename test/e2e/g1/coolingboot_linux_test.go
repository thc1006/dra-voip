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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
)

// booted is event seq of the one process of boot, at s seconds of its
// CLOCK_BOOTTIME.
func booted(boot string, seq uint64, s int64, kind, data string) events.Event {
	return events.Event{Seq: seq, Process: "p-" + boot, BootID: boot, Boottime: s * int64(time.Second), Kind: kind, Data: []byte(data)}
}

// moveB0 is the data of b0's move from one state to another.
func moveB0(from, to string) string { return `{"block":"b0","from":"` + from + `","to":"` + to + `"}` }

// rebooted is b0 cooling across a reboot, its base 0 from 25 s of the
// new boot, the table back at 27 s and b0 Available at 56 s.
func rebooted() Rebooted {
	return Rebooted{Block: "b0", Boots: [2]string{"old", "new"},
		Record: []events.Event{
			booted("old", 1, 10, "self-check", `{}`),
			booted("old", 2, 500, "block-state", moveB0("Cleaning", "Cooling")),
			booted("new", 1, 20, "self-check", `{}`),
			booted("new", 2, 25, "register", `{}`),
			booted("new", 3, 56, "block-state", moveB0("Cooling", "Available")),
		},
		Before: state.BlockRecord{State: "Cooling", StateBootID: "old", CoolingBase: 1},
		After:  state.BlockRecord{State: "Cooling", StateBootID: "new", StateBoottime: 25 * int64(time.Second)},
		Table:  27 * int64(time.Second)}
}

func TestCoolingBoot(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		judge      func(Rebooted) Observation
		change     func(*Rebooted)
		want       string
	}{
		{"cooled", "precondition", CoolingBootPrecondition, func(*Rebooted) {}, "holds"},
		{"same boot", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Boots[1] = "old" }, "void"},
		{"no boot read after", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Boots[1] = "" }, "void"},
		{"no boot read before", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Boots[0] = "" }, "void"},
		{"Cleaning before", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Before.State = "Cleaning" }, "void"},
		{"held", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Before.ClaimUID = "u1" }, "void"},
		{"base 0 before", "precondition", CoolingBootPrecondition, func(c *Rebooted) { c.Before.CoolingBase = 0 }, "void"},
		{"Available before", "precondition", CoolingBootPrecondition, func(c *Rebooted) {
			c.Record[1] = booted("old", 2, 500, "block-state", moveB0("Cooling", "Available"))
		}, "void"},

		{"rebased", "base", CoolingBootBase, func(*Rebooted) {}, "holds"},
		{"old base", "base", CoolingBootBase, func(c *Rebooted) { c.After.CoolingBase = 1 }, "fail"},
		{"old boot", "base", CoolingBootBase, func(c *Rebooted) { c.After.StateBootID = "old" }, "fail"},
		{"before the start", "base", CoolingBootBase, func(c *Rebooted) { c.After.StateBoottime = 10 * int64(time.Second) }, "fail"},
		{"not Cooling", "base", CoolingBootBase, func(c *Rebooted) { c.After.State = "Available" }, "void"},
		{"record from event 2", "base", CoolingBootBase, func(c *Rebooted) { c.Record = append(c.Record[:2], c.Record[3:]...) }, "void"},
		{"two processes", "base", CoolingBootBase, func(c *Rebooted) {
			e := booted("new", 1, 40, "self-check", `{}`)
			e.Process = "p-new-2"
			c.Record = append(c.Record, e)
		}, "void"},

		{"full cooling", "timer", CoolingBootTimer, func(*Rebooted) {}, "holds"},
		{"short cooling", "timer", CoolingBootTimer, func(c *Rebooted) {
			c.Record[4] = booted("new", 3, 45, "block-state", moveB0("Cooling", "Available"))
		}, "fail"},
		{"quarantined early", "timer", CoolingBootTimer, func(c *Rebooted) {
			c.Record[4] = booted("new", 3, 45, "block-state", moveB0("Cooling", "Quarantined"))
		}, "holds"},
		{"no new boot", "timer", CoolingBootTimer, func(c *Rebooted) { c.Record = c.Record[:2] }, "void"},

		{"table late", "no-table", CoolingBootNoTable, func(c *Rebooted) {
			c.Table = 70 * int64(time.Second)
			c.Record[4] = booted("new", 3, 71, "block-state", moveB0("Cooling", "Available"))
		}, "holds"},
		{"moved without the table", "no-table", CoolingBootNoTable, func(c *Rebooted) { c.Table = 70 * int64(time.Second) }, "fail"},
		{"table back soon", "no-table", CoolingBootNoTable, func(*Rebooted) {}, "void"},
		{"table back within two rounds", "no-table", CoolingBootNoTable, func(c *Rebooted) {
			c.Table = 60 * int64(time.Second)
			c.Record[4] = booted("new", 3, 61, "block-state", moveB0("Cooling", "Available"))
		}, "void"},
		{"no register", "no-table", CoolingBootNoTable, func(c *Rebooted) {
			c.Table = 70 * int64(time.Second)
			c.Record[3] = booted("new", 2, 25, "register-result", `{}`)
			c.Record[4] = booted("new", 3, 71, "block-state", moveB0("Cooling", "Available"))
		}, "void"},
	} {
		c := rebooted()
		tc.change(&c)
		o := tc.judge(c)
		if o.Kind != "cooling-boot-"+tc.kind || string(o.Result) != tc.want {
			t.Errorf("%s: got %s %s %q, want cooling-boot-%s %s", tc.name, o.Kind, o.Result, o.Reasons, tc.kind, tc.want)
		}
	}
}
