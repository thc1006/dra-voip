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

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// bounds are the earliest and the latest that a time can be, or the least
// and the most of an interval, in ns. They are equal when it is known.
type bounds [2]int64

func known(t int64) bounds { return bounds{t, t} }

// until returns the interval from b to end.
func (b bounds) until(end bounds) bounds { return bounds{end[0] - b[1], end[1] - b[0]} }

// reusePath is what a block goes through when its relay is replaced
// without a fault.
var reusePath = []string{"Draining", "Cleaning", "Cooling", "Available", "Prepared", "Starting", "Serving"}

// times reads, from the node's log and that of swap's old relay, how long
// the steps of the reuse took, on the node's CLOCK_BOOTTIME, and how often
// dra-voip-node restarted. A restart must fall between Cleaning and
// Available.
func (t target) times(s swap, nodeLog, relayLog []byte) (map[string]bounds, int, error) {
	record, err := g1.ReadEvents(bytes.NewReader(nodeLog))
	if err != nil {
		return nil, 0, err
	}
	if _, lost := g1.Whole(record); lost != "" {
		return nil, 0, errors.New(lost)
	}
	if record[0].BootID != s.To.BootID {
		return nil, 0, errors.New("the node's log is of another boot than the samples")
	}
	slices.SortStableFunc(record, func(a, b events.Event) int { return cmp.Compare(a.Boottime, b.Boottime) })
	if record[0].Boottime > s.Begin.Boottime {
		return nil, 0, errors.New("the node's log starts after the first sample")
	}
	var path []string
	went := map[string]int64{}
	var stops, starts []int64
	var authorized int64
	offset := bounds{record[0].Realtime - record[0].Boottime, record[0].Realtime - record[0].Boottime}
	for _, e := range record {
		if e.Boottime < s.Begin.Boottime || e.Boottime > s.To.Boottime {
			continue
		}
		offset = bounds{min(offset[0], e.Realtime-e.Boottime), max(offset[1], e.Realtime-e.Boottime)}
		var d struct{ Block, To, Claim, Epoch, Result string }
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return nil, 0, fmt.Errorf("event %d of process %s: %w", e.Seq, e.Process, err)
		}
		switch {
		case e.Seq == 1:
			starts = append(starts, e.Boottime)
		case e.Kind == "stop":
			stops = append(stops, e.Boottime)
		case e.Kind == "block-state" && d.Block == t.Block:
			path, went[d.To] = append(path, d.To), e.Boottime
		case e.Kind == "authorize-result" && d.Claim == s.Next.Spec.ClaimUID && d.Epoch == s.Next.Spec.Epoch && d.Result == "OK" && authorized == 0:
			authorized = e.Boottime
		}
	}
	if !slices.Equal(path, reusePath) {
		return nil, 0, fmt.Errorf("the block went through %q, want %q", path, reusePath)
	}
	if authorized < went["Available"] {
		return nil, 0, errors.New("no authorization of the next relay after the block was Available")
	}
	if len(stops) != len(starts) || len(starts) > 1 {
		return nil, 0, fmt.Errorf("dra-voip-node stopped %d times and started %d times, want at most one restart", len(stops), len(starts))
	}
	if len(starts) == 1 && (stops[0] < went["Cleaning"] || starts[0] < stops[0] || starts[0] > went["Available"]) {
		return nil, 0, errors.New("dra-voip-node restarted outside Cleaning and Cooling")
	}
	ended, err := relayEnd(relayLog)
	if err != nil {
		return nil, 0, err
	}
	end := bounds{ended[0] - offset[1], ended[1] - offset[0]}
	if end[0] < s.Begin.Boottime || end[1] > went["Cleaning"] {
		return nil, 0, errors.New("the old relay did not end between the first sample and Cleaning")
	}
	available := known(went["Available"])
	steps := map[string]bounds{
		"relayEndToAvailable":   end.until(available),
		"relayEndToCleaning":    end.until(known(went["Cleaning"])),
		"cleaningToCooling":     known(went["Cleaning"]).until(known(went["Cooling"])),
		"coolingToAvailable":    known(went["Cooling"]).until(available),
		"availableToAuthorized": available.until(known(authorized)),
		"availableToCandidate":  available.until(bounds{max(s.From.Boottime, authorized), s.To.Boottime}),
	}
	return steps, len(starts), nil
}

var shutdown = regexp.MustCompile(`(?m)^\[(\d+)\.(\d{6})\] .* shutting down$`)

// relayEnd returns when RTPengine logged that it shuts down, on the node's
// CLOCK_REALTIME in ns. The relay's process ends after it. The log cuts the
// time to microseconds.
func relayEnd(log []byte) (bounds, error) {
	m := shutdown.FindAllSubmatch(log, -1)
	if len(m) != 1 {
		return bounds{}, fmt.Errorf("the old relay's log has %d shutdowns of RTPengine, want 1", len(m))
	}
	us, err := strconv.ParseInt(string(m[0][1])+string(m[0][2]), 10, 64)
	return bounds{us * 1000, us*1000 + 999}, err
}
