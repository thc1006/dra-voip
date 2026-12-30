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
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// ReadEvents returns the event record in the log of dra-voip-node or of
// D11-G1's observer. A hard reset can leave zeros where the last lines of
// the boot before were, and the next boot's first line follows them;
// that line is read without the zeros. A line that LogCut refuses, or an
// event that a kill cut, is an error. With an error come the events before
// that line, with its own when only the newline is missing, and after an
// error of kubelet those of the lines that follow it too.
func ReadEvents(log io.Reader) ([]events.Event, error) {
	var out []events.Event
	var unread error
	for e, err := range eventLines(log) {
		switch {
		case err == nil:
			out = append(out, e)
		case errors.Is(err, g0a.ErrKubelet):
			unread = cmp.Or(unread, err)
		default:
			return out, cmp.Or(unread, err)
		}
	}
	return out, unread
}

// eventLines yields what ReadEvents reads, goes on after an event line it
// cannot read, and yields an error for each.
func eventLines(log io.Reader) iter.Seq2[events.Event, error] {
	return func(yield func(events.Event, error) bool) {
		r := bufio.NewReader(log)
		for n := 1; ; n++ {
			text, err := r.ReadString('\n')
			switch {
			case errors.Is(err, io.EOF) && text == "":
				return
			case err != nil && !errors.Is(err, io.EOF):
				yield(events.Event{}, err)
				return
			}
			cut := LogCut([]byte(text))
			if line, ok := strings.CutPrefix(strings.TrimLeft(text, "\x00"), events.Prefix); ok {
				var e events.Event
				err := json.Unmarshal([]byte(line), &e)
				if err != nil && cut == nil {
					cut = fmt.Errorf("event: %w", err)
				}
				if err == nil && !yield(e, nil) {
					return
				}
			}
			if cut != nil && !yield(events.Event{}, fmt.Errorf("line %d: %w", n, cut)) {
				return
			}
		}
	}
}

// gap returns the place in record, from 1, of the first event that neither
// follows the one before it nor starts a process, or 0 without one.
func gap(record []events.Event) int {
	var last events.Event
	for i, e := range record {
		if e.Seq != 1 && (e.Process != last.Process || e.Seq != last.Seq+1) {
			return i + 1
		}
		last = e
	}
	return 0
}

// untilGap returns the events of record before its first gap, and whether
// it has none; a gap voids c. A process that wrote no stop may have lost
// its last events, which is a gap from the first event that begun reports.
func (c *check) untilGap(record []events.Event, begun func(events.Event) bool) ([]events.Event, bool) {
	end, why := len(record), ""
	if i := gap(record); i > 0 {
		end, why = i-1, fmt.Sprintf("event %d is missing from the record", i)
	}
	began := false
	for i, e := range record[:end] {
		if began && e.Seq == 1 && record[i-1].Kind != "stop" {
			end, why = i, fmt.Sprintf("the process before event %d of the record wrote no stop", i+1)
			break
		}
		began = began || begun(e)
	}
	if why != "" {
		c.voidf("observation-requirement", "%s", why)
	}
	return record[:end], why == ""
}

// anyEvent is untilGap's begun for a record that starts with the case.
func anyEvent(events.Event) bool { return true }

// ofClaim reports, for untilGap, an event of one of the claims, the call
// of a Prepare or an Unprepare included.
func ofClaim(uids ...string) func(events.Event) bool {
	return func(e events.Event) bool {
		var d struct {
			Claim  string
			Claims []string
		}
		return json.Unmarshal(e.Data, &d) == nil &&
			slices.ContainsFunc(append(d.Claims, d.Claim), func(uid string) bool { return slices.Contains(uids, uid) })
	}
}

// Whole returns the boottime up to which no process of record lost an
// event, and why: a gap in a process's sequence numbers, or a process,
// not the last, that wrote no stop. An empty record, or one of two boots,
// is whole nowhere. The processes may come in any order. It cannot see a
// process that is not in record at all, or events lost at the end of the
// last process.
func Whole(record []events.Event) (int64, string) {
	if len(record) == 0 {
		return math.MinInt64, "the record has no events"
	}
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return math.MinInt64, fmt.Sprintf("the record holds boots %s and %s", record[0].BootID, e.BootID)
		}
	}
	// crictl ps, for one, lists the newest container first.
	record = slices.SortedStableFunc(slices.Values(record), func(a, b events.Event) int { return cmp.Compare(a.Boottime, b.Boottime) })
	complete, lost := int64(math.MaxInt64), ""
	seq, last, stopped := map[string]uint64{}, map[string]int64{}, map[string]bool{}
	var procs []string
	for _, e := range record {
		if e.Seq != seq[e.Process]+1 && last[e.Process] < complete {
			complete, lost = last[e.Process], fmt.Sprintf("process %s lost the events before its event %d", e.Process, e.Seq)
		}
		if seq[e.Process] == 0 {
			procs = append(procs, e.Process)
		}
		seq[e.Process], last[e.Process] = e.Seq, e.Boottime
		stopped[e.Process] = stopped[e.Process] || e.Kind == "stop"
	}
	// The log of a process that wrote no stop may have ended before the
	// process did; the last process still runs.
	for i, p := range procs[:max(len(procs)-1, 0)] {
		if !stopped[p] && last[p] < complete {
			complete, lost = last[p], fmt.Sprintf("process %s wrote no stop event before process %s", p, procs[i+1])
		}
	}
	return complete, lost
}
