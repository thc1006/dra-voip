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
	"math"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// handoverOrder judges the order in which A's block changed hands, from
// worker-a's record and the tap's udps. No datagram came to the block's
// media range from the start of the quiet window that let it into Cooling
// until it was Available. Call c, on callCPort, came after that. No
// socket scan in Cooling found a socket on the block's ports, and the
// last one before Available, by the node process that recorded Available,
// found none. The node never granted the block from another state than
// Available, which fails it by itself. What came too early fails it if
// tooEarly finds proof, and voids it otherwise, as it does after a lost
// event.
func handoverOrder(record []events.Event, holder string, udps []capture.UDP, block, epoch string, inRange func(netip.AddrPort) bool) (fails, voids []string) {
	fails = badGrants(record, block)
	complete, lost := g1.Whole(record)
	var window, cooling, available time.Time
	var last, clock int64 // clock is what the node's realtime was ahead of its boottime
	early := func(at int64, what string) (fails, voids []string) {
		if at > complete {
			return nil, []string{what + ", but after a lost event: " + lost}
		}
		return tooEarly(record, block, holder, at, what)
	}
	sockets, process := -1, "" // of the last process's last socket-set, if any
	for _, e := range record {
		if available.IsZero() {
			clock = e.Realtime - e.Boottime
			if e.Process != process {
				sockets, process = -1, e.Process
			}
		}
		var d struct {
			Block, Epoch, To string
			Start            int64
			Sockets          []json.RawMessage
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Block != block || !available.IsZero() {
			continue
		}
		t := time.Unix(0, e.Realtime)
		switch {
		case e.Kind == "quiet-window" && d.Epoch == epoch && cooling.IsZero():
			window = time.Unix(0, d.Start+clock)
		case e.Kind == "block-state" && d.To == "Cooling" && !window.IsZero():
			cooling = t
		case e.Kind == "block-state" && d.To == "Available" && !cooling.IsZero():
			available, last = t, e.Boottime
		case e.Kind == "socket-set":
			if sockets = len(d.Sockets); sockets > 0 && !cooling.IsZero() {
				f, v := early(e.Boottime, fmt.Sprintf("%d sockets on A's block at %s, in Cooling", sockets, t.UTC().Format(time.RFC3339Nano)))
				fails, voids = append(fails, f...), append(voids, v...)
			}
		}
	}
	const why = "worker-a's record does not show A's block go from a quiet window through Cooling to Available"
	never := time.Unix(0, math.MaxInt64)
	switch {
	case cooling.IsZero(): // call c's media still counts, but a window may restart
		window, available = never, never
		voids = append(voids, why)
	case available.IsZero(): // what came by then still counts
		available = never
		voids = append(voids, why)
	case last > complete:
		voids = append(voids, "A's block's Available comes after a lost event: "+lost)
	}
	if sockets != 0 {
		voids = append(voids, "worker-a's last socket scan before Available does not show A's block without sockets")
	}
	var callC []netip.Addr
	for _, ua := range topology.G0b().UAs {
		if ua.Name == "ua-a" || ua.Name == "ua-b" {
			callC = append(callC, ua.IP)
		}
	}
	ofC := func(a netip.AddrPort) bool {
		return slices.Contains(callC, a.Addr()) && (a.Port() == callCPort || a.Port() == callCPort+1)
	}
	var unsure []string
	for _, u := range udps {
		var why string
		switch {
		case !u.At.Before(available):
		case inRange(u.Dst) && !u.At.Before(window):
			why = "after the quiet window's start and before Available"
		case inRange(u.Dst) && ofC(u.Src), inRange(u.Src) && ofC(u.Dst):
			why = "of call c, before Available"
		}
		if why == "" {
			continue
		}
		f, v := early(u.At.UnixNano()-clock, fmt.Sprintf("a datagram from %s to %s at %s, %s", u.Src, u.Dst, u.At.UTC().Format(time.RFC3339Nano), why))
		if len(f) > 0 { // one shows it
			return append(fails, f...), voids
		}
		if unsure == nil {
			unsure = v
		}
	}
	return fails, append(voids, unsure...)
}
