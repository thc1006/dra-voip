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
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Times are the steps of block 1's handover from relay A to relay C, in ns
// of worker-a's CLOCK_BOOTTIME. The windows are the starts that the first
// and the last quiet-window event of A's epoch give. Every other time is
// that of the event, which the node writes after the step is committed.
type Times struct {
	Cleaning        int64 `json:"cleaning"`
	FirstWindow     int64 `json:"firstWindow"`
	LastWindow      int64 `json:"lastWindow"`
	Cooling         int64 `json:"cooling"`
	Available       int64 `json:"available"`
	Prepared        int64 `json:"prepared"`
	PrepareResult   int64 `json:"prepareResult"`
	Starting        int64 `json:"starting"`
	AuthorizeResult int64 `json:"authorizeResult"`
	Serving         int64 `json:"serving"`
}

// ReadTimes returns the times of the handover in the run directory dir. It
// is an error if the record shows that events were lost, or if a step is
// missing or out of order.
func ReadTimes(dir string) (Times, error) {
	h, _, err := readHandover(dir)
	if err != nil {
		return Times{}, err
	}
	if h.Unread != "" {
		return Times{}, errors.New(h.Unread)
	}
	return timesOf(h)
}

func timesOf(h Handover) (Times, error) {
	if _, lost := g1.Whole(h.Record); lost != "" {
		return Times{}, errors.New(lost)
	}
	turn, doubt := turnOf(h.Record, h.Block, h.Old)
	if doubt = cmp.Or(doubt, unlogged(turn, h.Block)); doubt != "" {
		return Times{}, errors.New(doubt)
	}
	var t Times
	states := []struct {
		name string
		at   *int64
	}{{"Cleaning", &t.Cleaning}, {"Cooling", &t.Cooling}, {"Available", &t.Available}, {"Prepared", &t.Prepared}, {"Starting", &t.Starting}, {"Serving", &t.Serving}}
	for _, e := range turn {
		var d struct {
			Block, To, Claim, CDIID, Result, Epoch, Restart string
			Start                                           int64
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue // of another kind, or a time is missing below
		}
		switch {
		case e.Kind == "block-state" && d.Block == h.Block && (t.Cleaning != 0 || d.To == "Cleaning"):
			if d.To != states[0].name {
				return Times{}, fmt.Errorf("%s went to %s at boottime %d, want %s", h.Block, d.To, e.Boottime, states[0].name)
			}
			*states[0].at = e.Boottime
			states = states[1:]
		case e.Kind == "quiet-window" && d.Block == h.Block && d.Epoch == h.OldEpoch:
			if t.FirstWindow == 0 && d.Restart != "first" {
				return Times{}, fmt.Errorf("the first recorded quiet window of %s restarted after a %s change", h.Block, d.Restart)
			}
			t.FirstWindow, t.LastWindow = cmp.Or(t.FirstWindow, d.Start), d.Start
		case e.Kind == "prepare-result" && d.Claim == h.New && d.CDIID != "":
			t.PrepareResult = cmp.Or(t.PrepareResult, e.Boottime)
		case e.Kind == "authorize-result" && d.Claim == h.New && d.Result == "OK":
			t.AuthorizeResult = cmp.Or(t.AuthorizeResult, e.Boottime)
		}
		if len(states) == 0 {
			break // what C does after is no part of it
		}
	}
	at := []int64{t.Cleaning, t.FirstWindow, t.LastWindow, t.Cooling, t.Available, t.Prepared, t.PrepareResult, t.Starting, t.AuthorizeResult, t.Serving}
	if slices.Contains(at, 0) || !slices.IsSorted(at) {
		return Times{}, fmt.Errorf("a time of %s's handover is missing or out of order: %+v", h.Block, t)
	}
	return t, nil
}
